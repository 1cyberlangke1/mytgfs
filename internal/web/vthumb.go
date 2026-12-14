package web

// 视频缩略图：转发 Telegram 自带的缩略图，并按「卷+路径+修改时间」缓存到磁盘。

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/natefinch/atomic"
	"golang.org/x/sync/singleflight"

	"mytgfs/internal/i18n"
)

// VideoThumbFunc 取指定文件的缩略图。
//
// 输入：ctx；volume 卷名；path 卷内路径
// 输出：缩略图字节；版本；error
// 预期：目录或不存在返回 os.ErrNotExist
type VideoThumbFunc func(ctx context.Context, volume, path string) ([]byte, string, error)

// handleFileVideoThumb 输出视频缩略图（GET /api/vthumb?vol=&path=&v=）。
//
// 输入：v 文件修改时间，仅用于让浏览器与磁盘缓存随覆盖失效
// 输出：image/jpeg；无缩略图 404；未接线 501
// 预期：命中磁盘缓存时不访问 Telegram；回源时按 singleflight 去重并原子写入缓存
func handleFileVideoThumb(dir string, fn VideoThumbFunc) http.HandlerFunc {
	var sf singleflight.Group
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, i18n.T("err.http_method"), http.StatusMethodNotAllowed)
			return
		}
		if fn == nil {
			http.Error(w, i18n.T("err.http_no_files"), http.StatusNotImplemented)
			return
		}
		q := r.URL.Query()
		vol, p := q.Get("vol"), q.Get("path")
		if vol == "" || p == "" {
			http.Error(w, i18n.T("err.http_bad_request"), http.StatusBadRequest)
			return
		}
		// 与 /api/poster 一致：卷名是缓存子目录的一段，不能带 .. 或分隔符
		if !safeVolumeDir(vol) {
			http.Error(w, i18n.T("err.http_bad_request"), http.StatusBadRequest)
			return
		}
		ver := q.Get("v")
		verKey := posterVersionKey(ver)
		ph := pathHash(vol, p)
		key := ph + "-" + verKey
		setCacheHeaders := func() {
			w.Header().Set("ETag", `"`+key+`"`)
			if ver != "" {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "private, max-age=86400")
			}
		}
		if etagMatches(r.Header.Get("If-None-Match"), key) {
			setCacheHeaders()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		cacheFile := posterPath(dir, vol, p, ver)
		if b, rerr := os.ReadFile(cacheFile); rerr == nil && len(b) > 0 {
			setCacheHeaders()
			writeThumb(w, b)
			return
		}
		sfKey := vol + "\x00" + p + "\x00" + verKey
		ch := sf.DoChan(sfKey, func() (any, error) {
			if b, rerr := os.ReadFile(cacheFile); rerr == nil && len(b) > 0 {
				return b, nil
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
			defer cancel()
			data, _, err := fn(ctx, vol, p)
			if err != nil {
				return nil, err
			}
			if len(data) == 0 {
				return []byte(nil), nil
			}
			if mkErr := os.MkdirAll(filepath.Dir(cacheFile), 0o755); mkErr == nil {
				if wErr := atomic.WriteFile(cacheFile, bytes.NewReader(data)); wErr == nil {
					maybePruneThumbs(dir)
				}
			}
			return data, nil
		})
		var res singleflight.Result
		select {
		case res = <-ch:
		case <-r.Context().Done():
			return
		}
		if res.Err != nil {
			if errors.Is(res.Err, os.ErrNotExist) {
				http.Error(w, i18n.T("err.http_not_found"), http.StatusNotFound)
				return
			}
			http.Error(w, i18n.T("err.thumb_fetch"), http.StatusBadGateway)
			return
		}
		data, _ := res.Val.([]byte)
		if len(data) == 0 {
			http.Error(w, i18n.T("err.thumb_missing"), http.StatusNotFound)
			return
		}
		setCacheHeaders()
		writeThumb(w, data)
	}
}
