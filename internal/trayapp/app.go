package trayapp

// 托盘主管进程入口：参数校验后把运行期状态交给 trayRuntime。

import (
	"cmp"
	"fmt"

	"mytgfs/internal/app"
	"mytgfs/internal/config"
	"mytgfs/internal/crypto"
	"mytgfs/internal/i18n"
)

// Options 是托盘启动参数。
type Options struct {
	ConfigPath string // 配置文件路径，空则 config.toml
	// SingleInstance 为 true 时启用进程级单实例锁；第二个实例只唤起已有窗口后退出
	SingleInstance bool
	// SetupAllowed 为 true 时，缺 API 凭证不再直接报错，只开登录面板；
	// 安卓没有命令行先跑 auth，首次启动靠面板填凭证与 bot token
	SetupAllowed bool
}

// Run 运行托盘主管进程，阻塞到退出。
//
// 输入：opts 启动参数
// 输出：启动阶段失败返回 error；正常退出返回 nil
// 预期：配置或凭据缺失时不进入 GUI 初始化；其余运行期状态由 trayRuntime 持有
func Run(opts Options) error {
	cfgPath := cmp.Or(opts.ConfigPath, config.DefaultConfigPath)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		if opts.SetupAllowed {
			return runSetupPanel(cfgPath)
		}
		return fmt.Errorf("%s: %w", i18n.T("err.config_read"), err)
	}
	if cfg.APIHash() == "" {
		if opts.SetupAllowed {
			return runSetupPanel(cfgPath)
		}
		return fmt.Errorf("%s", i18n.T("err.missing_api_hash"))
	}
	key, err := crypto.LoadOrCreateKey(app.DefaultKeyPath)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("err.session_key_prefix"), err)
	}

	rt := newTrayRuntime(opts, cfg, cfgPath, key)
	return rt.run()
}
