package main

// `mytgfs shell` 子命令：常驻一个卷会话的交互式命令行。
//
// 用法：
//   mytgfs [--dir 目录] shell [--name 卷]
// 输入：标准输入逐行命令；双引号可包裹含空格的路径
// 输出：命令结果写 stdout，提示符与错误写 stderr
// 预期：
//   - 一次连接、一次索引；cd 之后相对路径按当前目录解析
//   - 单条命令失败只打印错误，不退出；quit/exit 或输入结束才返回
//   - --json 不可用：交互场景的 stdout 要留给命令结果

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode"

	"mytgfs/internal/app"
	"mytgfs/internal/fm"
	"mytgfs/internal/i18n"
	"mytgfs/internal/ui"
	"mytgfs/internal/vfs"
)

// errShellQuit 表示用户输入了退出命令。
var errShellQuit = errors.New("quit")

// outln 把一行人读结果写到 shell 自己的 stdout。
//
// 输入：args 任意可打印值
// 输出：写入 sh.out
// 预期：嵌入场景可重定向；不使用进程级 os.Stdout
func (sh *shell) outln(args ...any) {
	fmt.Fprintln(sh.out, args...)
}

// outf 把格式化结果写到 shell 自己的 stdout。
func (sh *shell) outf(format string, args ...any) {
	fmt.Fprintf(sh.out, format, args...)
}

// shell 是一次交互式会话的状态。
type shell struct {
	ctx  context.Context
	a    *app.App
	vol  string
	s    *app.Session
	fsys *vfs.FileSystem
	f    fm.Files
	cwd  string
	out  io.Writer
	errw io.Writer
	// reporter 在文件模式显示上传进度
	reporter *uploadReporter
}

// runShell 启动交互式 shell。
//
// 输入：--name 卷名；位置参数不允许
// 输出：退出码 0；会话建立失败按普通命令失败退出 1
// 预期：--json 直接按用法错误退出 2
func runShell(args []string) {
	if ui.JSONMode() {
		ui.Error("usage", fmt.Errorf("%s", i18n.T("err.shell_json")))
		os.Exit(2)
	}
	fs := flag.NewFlagSet("shell", flag.ExitOnError)
	name := fs.String("name", "", i18n.T("cli.flag.volume"))
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		usage()
		os.Exit(2)
	}
	withVolume(*name, true, func(ctx context.Context, a *app.App, volName string, s *app.Session, fsys *vfs.FileSystem, f fm.Files) error {
		sh := &shell{
			ctx: ctx, a: a, vol: volName, s: s, fsys: fsys, f: f,
			cwd: baseDir(), out: os.Stdout, errw: os.Stderr,
			reporter: newUploadReporter(os.Stderr),
		}
		// 队列默认只往面板推进度；shell 要把同一份进度打到 stderr
		if sh.reporter != nil {
			fsys.SetUploadProgress(sh.reporter.report)
			defer fsys.SetUploadProgress(nil)
		}
		return sh.loop(os.Stdin)
	})
}

// loop 逐行读取并执行命令。
//
// 输入：in 命令来源（通常是标准输入）
// 输出：输入结束或 quit 返回 nil；读错误原样返回
// 预期：空行与解析失败都不退出
func (sh *shell) loop(in io.Reader) error {
	interactive := isCharDevice(os.Stdin)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	if interactive {
		fmt.Fprintln(sh.errw, i18n.T("shell.banner", sh.vol, sh.cwd))
	}
	for {
		if interactive {
			fmt.Fprintf(sh.errw, i18n.T("shell.prompt"), sh.cwd)
		}
		if !sc.Scan() {
			return sc.Err()
		}
		args := splitArgs(sc.Text())
		if len(args) == 0 {
			continue
		}
		if err := sh.dispatch(args); err != nil {
			if errors.Is(err, errShellQuit) {
				return nil
			}
			fmt.Fprintf(sh.errw, "FAIL: %v\n", err)
		}
	}
}

// dispatch 按命令名分发。
//
// 输入：args 首个元素是命令名
// 输出：命令错误；errShellQuit 表示退出
// 预期：未知命令给出提示但不退出
func (sh *shell) dispatch(args []string) error {
	switch args[0] {
	case "help":
		sh.outln(i18n.T("shell.help"))
		return nil
	case "quit", "exit":
		return errShellQuit
	case "pwd":
		sh.outln(sh.cwd)
		return nil
	case "cd":
		return sh.cd(args[1:])
	case "ls":
		return sh.ls(args[1:])
	case "tree":
		return sh.tree(args[1:])
	case "du":
		return sh.du(args[1:])
	case "cat":
		return sh.cat(args[1:])
	case "get":
		return sh.get(args[1:])
	case "put":
		return sh.put(args[1:])
	case "rm":
		return sh.rm(args[1:])
	case "mkdir":
		return sh.mkdir(args[1:])
	case "mv":
		return sh.mv(args[1:])
	case "search":
		return sh.search(args[1:])
	case "sync":
		return sh.sync(args[1:])
	default:
		return fmt.Errorf("%s", i18n.T("shell.unknown", args[0]))
	}
}

// usageErr 生成用法错误。
//
// 输入：syntax 命令语法片段
// 输出：可直接打印的 error
// 预期：与 CLI 子命令的用法提示风格一致
func usageErr(syntax string) error {
	return fmt.Errorf("%s", i18n.T("shell.usage", syntax))
}

// resolve 把 shell 路径转成卷内绝对路径。
//
// 输入：p 用户输入（可相对当前目录）
// 输出：以 / 开头的干净路径
// 预期：绝对路径不受 cwd 影响；空串返回当前目录；反斜杠归一
func (sh *shell) resolve(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if p == "" {
		return sh.cwd
	}
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return path.Join(sh.cwd, p)
}

// splitArgs 按空白切分，支持双引号包裹含空格的路径。
//
// 输入：line 一行命令
// 输出：参数切片；引号本身不保留
// 预期：未闭合的引号把剩余内容当成一个参数，不报错
func splitArgs(line string) []string {
	var out []string
	var cur strings.Builder
	inQuote, has := false, false
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
			has = true
		case unicode.IsSpace(r) && !inQuote:
			if has {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if has {
		out = append(out, cur.String())
	}
	return out
}

// isCharDevice 判断文件是否连着终端。
//
// 输入：f 打开的文件
// 输出：是字符设备返回 true
// 预期：重定向输入时不打印提示符
func isCharDevice(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
