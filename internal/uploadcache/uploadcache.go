package uploadcache

// 上传断点的磁盘存储。
//
// 每个断点一个 JSON 文件：<dir>/<key>.json，key 用内容 sha256。
// 写入走临时文件 + rename，进程被杀时不会留下半个 JSON。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	natomic "github.com/natefinch/atomic"

	"mytgfs/internal/i18n"
	"mytgfs/internal/telegramstore"
)

// Store 是文件系统上的断点存储。
type Store struct {
	dir      string
	dirReady atomic.Bool
	mu       sync.Mutex
	// last 缓存每个断点路径最近一次成功落盘的序列化字节，
	// 相同状态重复 Save 时直接跳过原子写盘，降低磁盘写放大。
	last map[string][]byte
}

// New 创建断点存储。
//
// 输入：dir 存放目录，不存在时按需创建
// 输出：*Store
// 预期：目录创建失败不在这里报错，真正写盘时再暴露
func New(dir string) *Store { return &Store{dir: dir, last: make(map[string][]byte)} }

// Sweep 清理过期断点文件。
//
// 输入：dir 断点目录；maxAge 文件年龄上限（Telegram 服务端临时区约 24h 过期，
// 超过这个时间的断点即使还在也续不上，留着只会堆积）
// 输出：删除的文件数；目录不存在返回 0
// 预期：进程启动时调用一次；只删 .json 文件，不动其它内容
func Sweep(dir string, maxAge time.Duration) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	n := 0
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			n++
		}
	}
	return n
}

// Load 读取断点。
//
// 输入：key 断点键
// 输出：断点；文件不存在时返回 (nil, nil)
// 预期：内容损坏时记一条日志后返回 (nil, nil)，当作没有断点重传，不阻塞上传
func (s *Store) Load(key string) (*telegramstore.UploadResume, error) {
	p := s.path(key)
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.mu.Lock()
			delete(s.last, p)
			s.mu.Unlock()
			return nil, nil
		}
		return nil, err
	}
	var r telegramstore.UploadResume
	if err := json.Unmarshal(b, &r); err != nil {
		// 断点只是提速用的旁路数据：坏掉就重传，但必须让人能从日志看出
		// 「为什么这次没续传」，不能静默当作从来没有断点
		slog.Warn(i18n.T("log.upload_cache_bad", p), "err", err)
		return nil, nil
	}
	s.mu.Lock()
	if s.last == nil {
		s.last = make(map[string][]byte)
	}
	s.last[p] = b
	s.mu.Unlock()
	return &r, nil
}

// Save 写入断点。
//
// 输入：key 断点键；r 断点
// 输出：error
// 预期：序列化字节与上次落盘一致时跳过写盘；首次或目录丢失时按需建目录再原子替换；
// key 中的跨平台非法路径字符会被替换掉
func (s *Store) Save(key string, r *telegramstore.UploadResume) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	p := s.path(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.last[p]; ok && bytes.Equal(prev, b) {
		return nil
	}
	if !s.dirReady.Load() {
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			return err
		}
		s.dirReady.Store(true)
	}
	err = natomic.WriteFile(p, bytes.NewReader(b))
	if err != nil {
		// natefinch/atomic 使用 fmt.Errorf("%v") 包装错误，不保留底层 os.ErrNotExist 链；
		// 写失败时探测一次目录是否存在，若目录缺失则补建并重试。
		_, statErr := os.Stat(s.dir)
		if errors.Is(err, os.ErrNotExist) || errors.Is(statErr, os.ErrNotExist) {
			if mkErr := os.MkdirAll(s.dir, 0o755); mkErr != nil {
				return mkErr
			}
			s.dirReady.Store(true)
			err = natomic.WriteFile(p, bytes.NewReader(b))
		}
	}
	if err == nil {
		if s.last == nil {
			s.last = make(map[string][]byte)
		}
		s.last[p] = b
	}
	return err
}

// Clear 删除断点。
//
// 输入：key 断点键
// 输出：error
// 预期：文件不存在不算错误，同时清理内存去重缓存
func (s *Store) Clear(key string) error {
	p := s.path(key)
	s.mu.Lock()
	delete(s.last, p)
	err := os.Remove(p)
	s.mu.Unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

var keySanitizer = strings.NewReplacer(
	"/", "_",
	`\`, "_",
	":", "_",
	"..", "_",
	"*", "_",
	"?", "_",
	`"`, "_",
	"<", "_",
	">", "_",
	"|", "_",
	"\x00", "_",
)

// path 把 key 映射到磁盘路径。
//
// 输入：key
// 输出：合法文件名
// 预期：替换所有跨平台（含 Windows）非法路径字符与穿越段，避免出现子目录
func (s *Store) path(key string) string {
	safe := keySanitizer.Replace(key)
	safe = cmp.Or(safe, "unnamed")
	return filepath.Join(s.dir, safe+".json")
}
