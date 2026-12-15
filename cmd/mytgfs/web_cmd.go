//go:build !noweb

package main

// mytgfs CLI 入口（web 子命令）。
//
// 用法：
//   mytgfs auth bot                        bot 登录
//   mytgfs auth user                       手机号登录
//   mytgfs channel init --bot <username>   建私有频道并给 bot 提权
//   mytgfs sync [--limit N]                拉频道历史重建本地索引

import (
	"flag"
	"fmt"
	"net"
	"time"

	"mytgfs/internal/app"
	"mytgfs/internal/authsvc"
	"mytgfs/internal/autostart"
	"mytgfs/internal/config"
	"mytgfs/internal/datadir"
	"mytgfs/internal/i18n"
	"mytgfs/internal/push"
	"mytgfs/internal/sessionstore"
	"mytgfs/internal/tgclient"
	"mytgfs/internal/ui"
	"mytgfs/internal/uploadcache"
	"mytgfs/internal/web"
)

func runWeb(args []string) {
	fs := flag.NewFlagSet("web", flag.ExitOnError)
	port := fs.Int("port", 0, i18n.T("cli.flag.port_random"))
	_ = fs.Parse(args)
	portSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			portSet = true
		}
	})

	const cfgPath = config.DefaultConfigPath
	cfg, err := config.Load(cfgPath)

	// 端口优先级：命令行 --port > config.toml [web].port > 默认 8720
	portNum := cfg.Web.ListenPort()
	if portSet {
		portNum = *port
	}
	addr := fmt.Sprintf("127.0.0.1:%d", portNum)
	var listener net.Listener
	if portNum == 0 {
		// 先真正绑定再报地址：探测后关闭再重绑会被别的进程抢端口
		ln, lerr := net.Listen("tcp", "127.0.0.1:0")
		if lerr != nil {
			fatal(lerr.Error())
		}
		listener = ln
		addr = ln.Addr().String()
	}
	url := "http://" + addr
	ui.Out(i18n.T("cli.web_url", url))

	ctx, cancel := interruptContext()
	defer cancel()

	// 面板资源由前端构建产物内嵌，启停状态全部走 web.Options
	serve := func(opts web.Options) error {
		if listener != nil {
			return web.ServeListener(ctx, listener, cfgPath, opts)
		}
		return web.ServeWith(ctx, addr, cfgPath, opts)
	}

	pushHub := push.NewHub(ctx)
	if e2eMockRequested() {
		// e2e：不连 Telegram，只起面板与假数据层（假数据由 -tags e2e 的包装器挂上）
		if err := serve(web.Options{Push: pushHub}); err != nil {
			fatal(err.Error())
		}
		return
	}
	if err != nil || cfg.APIHash() == "" {
		// 没配置也能开面板：只有配置编辑
		if err := serve(web.Options{Push: pushHub, Auth: authsvc.New(authsvc.Paths{ConfigPath: cfgPath}), Autostart: autostart.Control{}}); err != nil {
			fatal(err.Error())
		}
		return
	}

	client := tgclient.New(cfg.Telegram.APIID, cfg.APIHash(),
		&sessionstore.Encrypted{Path: app.DefaultSessionPath, Key: mustSessionKey()},
		tgclient.Options{BotToken: cfg.BotToken()})

	// ---- 本地优先：面板与卷都不等 Telegram 建连 ----
	//
	// 本地索引在 SQLite 里：列目录、看大小、改名排队都不需要网络。
	// 这里先备好装配根、注册表、封面服务与 HTTP 端口，连接循环稍后
	// 才把真实客户端接线进来；未接线期间读写频道内容返回「还没连上」。
	rt := newWebRuntime(ctx, cfg, cfgPath, pushHub, client)

	// 启动即对齐：配置里启用的卷全部挂上
	rt.reconcile(true)
	// 断点断片超过一天就清：Telegram 服务端临时区约一天过期，续不上的断点只会堆积
	uploadcache.Sweep(datadir.Path("uploads"), 24*time.Hour)
	rt.startReconcileLoop(cfg.Mount.SyncSeconds)

	// 面板先起来：本地索引已挂好，端口与静态资源不等 Telegram 建连
	serveErr := make(chan error, 1)
	go func() {
		serr := serve(rt.webOptions(cfg.Downloads.EffectiveDir()))
		if serr != nil {
			cancel() // 面板起不来：别让连接循环空等
		}
		serveErr <- serr
	}()

	// 连接循环：拿到已认证客户端后才接线；连上之前所有卷只读本地索引
	err = rt.runClientLoop(cfg.Mount.DownloadConnections())
	rt.disconnect()
	if err != nil && ctx.Err() == nil {
		if !tgclient.IsAuthLost(err) {
			rt.stopSync()
			fatal(err.Error())
		}
		rt.setConnCode("auth_lost")
		// 会话失效：面板仍可用本地索引，提示用户去面板重新登录
		ui.Errf("%s\n", i18n.T("err.auth_lost_hint"))
	}
	serr := <-serveErr
	rt.stopSync()
	if serr != nil {
		fatal(serr.Error())
	}
	rt.closeVolumes()
}
