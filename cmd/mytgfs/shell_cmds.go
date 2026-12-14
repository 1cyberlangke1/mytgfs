package main

// 交互式 Shell 子命令实现：目录浏览、传输、增删改查与增量同步。

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"mytgfs/internal/i18n"
	tgsync "mytgfs/internal/sync"
)

// cd 切换当前目录。
//
// 输入：args 0..1 个目录；无参数回到卷根
// 输出：目录不存在或不是目录时报错
// 预期：只在确认是目录后才更新 cwd
func (sh *shell) cd(args []string) error {
	if len(args) > 1 {
		return usageErr("cd [目录]")
	}
	dir := "/"
	if len(args) == 1 {
		dir = sh.resolve(args[0])
	}
	info, err := sh.f.Info(sh.ctx, dir)
	if err != nil {
		return err
	}
	if !info.Dir {
		return fmt.Errorf("%s", i18n.T("shell.not_dir", dir))
	}
	sh.cwd = dir
	return nil
}

// ls 列出目录。
func (sh *shell) ls(args []string) error {
	if len(args) > 1 {
		return usageErr("ls [目录]")
	}
	dir := sh.cwd
	if len(args) == 1 {
		dir = sh.resolve(args[0])
	}
	entries, err := sh.f.List(sh.ctx, dir)
	if err != nil {
		return err
	}
	printLsTo(sh.out, dir, entries)
	return nil
}

// tree 打印目录树。
//
// 输入：可选 --depth N / --depth=N 与一个目录
// 输出：树形文本
// 预期：层数 0 表示不限
func (sh *shell) tree(args []string) error {
	depth := 0
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--depth" {
			if i+1 >= len(args) {
				return usageErr("tree [--depth N] [目录]")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil {
				return usageErr("tree [--depth N] [目录]")
			}
			depth = n
			continue
		}
		if v, ok := strings.CutPrefix(a, "--depth="); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageErr("tree [--depth N] [目录]")
			}
			depth = n
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) > 1 {
		return usageErr("tree [--depth N] [目录]")
	}
	dir := sh.cwd
	if len(rest) == 1 {
		dir = sh.resolve(rest[0])
	}
	root, err := walkTree(sh.ctx, sh.f, dir, path.Base(dir), 0, depth)
	if err != nil {
		return err
	}
	printTree(root, "", true)
	return nil
}

// du 汇总目录体积。
func (sh *shell) du(args []string) error {
	if len(args) > 1 {
		return usageErr("du [目录]")
	}
	dir := sh.cwd
	if len(args) == 1 {
		dir = sh.resolve(args[0])
	}
	var entries []duEntry
	if _, _, err := walkDu(sh.ctx, sh.f, dir, &entries); err != nil {
		return err
	}
	printDu(entries)
	return nil
}

// cat 输出文件内容。
func (sh *shell) cat(args []string) error {
	if len(args) < 1 {
		return usageErr("cat <路径...>")
	}
	for _, a := range args {
		if err := catOne(sh.ctx, sh.f, sh.resolve(a), sh.out); err != nil {
			return err
		}
	}
	return nil
}

// get 下载文件。
//
// 输入：远端路径；可选本地路径（相对进程当前目录，"-" 写标准输出）
// 输出：GET 行
// 预期：与独立 get 命令同样的续传与进度行为
func (sh *shell) get(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return usageErr("get <远端> [本地]")
	}
	remote := sh.resolve(args[0])
	local := path.Base(remote)
	if len(args) == 2 {
		local = args[1]
	}
	written, resumed, err := getFile(sh.ctx, sh.f, remote, local)
	if err != nil {
		return err
	}
	sh.outf("GET %s -> %s bytes=%d resumed=%d\n", remote, local, written, resumed)
	return nil
}

// put 上传本地文件或目录。
//
// 输入：可选 --remote 目录（相对当前目录）与若干本地路径（相对进程当前目录）
// 输出：每个文件的 PUT/FAIL 行与汇总
// 预期：与独立 put 命令共用展开、队列与进度逻辑
func (sh *shell) put(args []string) error {
	remoteBase := sh.cwd
	var locals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--remote" {
			if i+1 >= len(args) {
				return usageErr("put [--remote 目录] <本地...>")
			}
			i++
			remoteBase = sh.resolve(args[i])
			continue
		}
		if v, ok := strings.CutPrefix(a, "--remote="); ok {
			remoteBase = sh.resolve(v)
			continue
		}
		locals = append(locals, a)
	}
	if len(locals) == 0 {
		return usageErr("put [--remote 目录] <本地...>")
	}
	items, err := collectPutItems(locals, remoteBase)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return errors.New(i18n.T("err.put_no_files"))
	}
	uploaded, failed := putMany(sh.ctx, sh.fsys, items, sh.reporter)
	sh.outln(i18n.T("put.summary", len(uploaded), len(failed)))
	return nil
}

// rm 删除文件或目录。
func (sh *shell) rm(args []string) error {
	if len(args) < 1 {
		return usageErr("rm <路径...>")
	}
	for _, a := range args {
		p := sh.resolve(a)
		if err := sh.f.Remove(sh.ctx, p); err != nil {
			return err
		}
		sh.outf("RM %s:%s\n", sh.vol, p)
	}
	return nil
}

// mkdir 创建目录。
func (sh *shell) mkdir(args []string) error {
	if len(args) != 1 {
		return usageErr("mkdir <目录>")
	}
	p := sh.resolve(args[0])
	if err := sh.f.Mkdir(sh.ctx, p); err != nil {
		return err
	}
	sh.outf("MKDIR %s:%s\n", sh.vol, p)
	return nil
}

// mv 移动或改名。
//
// 输入：源、目标；目标以 / 结尾时当作目录并补上源文件名
// 输出：MV 行
// 预期：与独立 mv 命令相同的覆盖检查
func (sh *shell) mv(args []string) error {
	if len(args) != 2 {
		return usageErr("mv <源> <目标>")
	}
	from := sh.resolve(args[0])
	to := sh.resolve(args[1])
	if strings.HasSuffix(args[1], "/") || strings.HasSuffix(args[1], `\`) {
		to = path.Join(to, path.Base(from))
	}
	if err := sh.f.Move(sh.ctx, from, to); err != nil {
		return err
	}
	sh.outf("MV %s:%s -> %s\n", sh.vol, from, to)
	return nil
}

// search 按文件名递归搜索当前目录。
func (sh *shell) search(args []string) error {
	limit := 100
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--limit" {
			if i+1 >= len(args) {
				return usageErr("search [--limit N] <关键词>")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil {
				return usageErr("search [--limit N] <关键词>")
			}
			limit = n
			continue
		}
		if v, ok := strings.CutPrefix(a, "--limit="); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageErr("search [--limit N] <关键词>")
			}
			limit = n
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) != 1 {
		return usageErr("search [--limit N] <关键词>")
	}
	hits, err := sh.f.Search(sh.ctx, sh.cwd, rest[0], limit)
	if err != nil {
		return err
	}
	printSearchTo(sh.out, hits)
	return nil
}

// sync 应用频道增量或重建索引。
//
// 输入：可选 --limit N / --limit=N 与 --rebuild
// 输出：统计行
// 预期：只作用于当前 shell 的卷
func (sh *shell) sync(args []string) error {
	limit := 100
	rebuild := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--rebuild" {
			rebuild = true
			continue
		}
		if a == "--limit" {
			if i+1 >= len(args) {
				return usageErr("sync [--limit N] [--rebuild]")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil {
				return usageErr("sync [--limit N] [--rebuild]")
			}
			limit = n
			continue
		}
		if v, ok := strings.CutPrefix(a, "--limit="); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageErr("sync [--limit N] [--rebuild]")
			}
			limit = n
			continue
		}
		return usageErr("sync [--limit N] [--rebuild]")
	}
	if rebuild {
		nodes, err := sh.a.AllNodes(sh.ctx, sh.s.Volume.ChatID)
		if err != nil {
			return err
		}
		n, err := tgsync.Rebuild(sh.ctx, sh.s.Index, nodes)
		if err != nil {
			return err
		}
		sh.outln(i18n.T("cli.rebuild_stats", n))
		return nil
	}
	d := &tgsync.TelegramChannelDiffer{API: sh.s.Client.API(), ChannelID: sh.s.Volume.ChatID}
	res, err := tgsync.SyncChannel(sh.ctx, sh.s.Index, d, sh.s.Store(), limit)
	if err != nil {
		return err
	}
	if res.Truncated {
		sh.outln(i18n.T("warn.diff_too_long"))
	}
	sh.outln(i18n.T("cli.sync_stats", res.Pulled, res.Deleted, res.Pts, res.Rounds))
	return nil
}
