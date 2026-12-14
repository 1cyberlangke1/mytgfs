package web

// 状态快照与同步接口：/api/state、/api/sync。

import (
	"net/http"
	"sync"

	"mytgfs/internal/i18n"
)

// volumeState 是面板展示一卷所需的最小信息。
type volumeState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Title 是频道标题（Telegram 侧显示名）；空表示读不到，面板回落到 Name
	Title   string `json:"title"`
	Entries int64  `json:"entries"`
	Used    int64  `json:"used"`
	// Cover 是频道头像版本（photo id）；空串表示没有头像
	Cover string `json:"cover"`
}

// handleAPIState 返回整页初始化需要的快照。
func handleAPIState(api *filesAPI, opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
			return
		}
		vols := make([]volumeState, 0, 4)
		if api != nil {
			names := api.volumes()
			vols = make([]volumeState, len(names))
			var wg sync.WaitGroup
			for i, name := range names {
				wg.Go(func() {
					var files, used int64
					if api.stats != nil {
						files, used, _ = api.stats(name)
					}
					var coverVer, title string
					if opts.Cover != nil {
						var cwg sync.WaitGroup
						cwg.Go(func() {
							if v, cerr := opts.Cover.CoverVersion(r.Context(), name); cerr == nil {
								coverVer = v
							}
						})
						cwg.Go(func() {
							// 标题读不到不算错误：面板回落到卷名，不能让整页状态失败
							if v, terr := opts.Cover.Title(r.Context(), name); terr == nil {
								title = v
							}
						})
						cwg.Wait()
					}
					vols[i] = volumeState{
						ID:      name,
						Name:    name,
						Title:   title,
						Entries: files,
						Used:    used,
						Cover:   coverVer,
					}
				})
			}
			wg.Wait()
		}
		resp := map[string]any{"volumes": vols}
		// 首次安装（安卓全新包）还没有凭证：面板据此直接落到账号设置页，
		// 不能让用户先看到一堆空数据再自己找登录入口
		if opts.Auth != nil {
			st := opts.Auth.Status()
			resp["login_ready"] = st.APIID > 0 && st.APIHashSet
		}
		resp["caps"] = map[string]bool{
			"createVolume": opts.CreateVolume != nil,
			"deleteVolume": opts.DeleteVolume != nil,
			"attachVolume": opts.AttachVolume != nil,
			"listChannels": opts.Channels != nil,
			"login":        opts.Auth != nil,
			"autostart":    opts.Autostart != nil,
			"cover":        opts.Cover != nil,
			"rebuild":      opts.Rebuild != nil,
		}
		if opts.Status != nil {
			if st, err := opts.Status(r.Context()); err == nil {
				resp["status"] = st
			}
		}
		replyJSON(w, http.StatusOK, resp)
	}
}

// handleAPISync 触发一次增量同步。
func handleAPISync(opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePost(w, r) {
			return
		}
		if opts.Sync == nil {
			replyJSONError(w, http.StatusNotImplemented, i18n.T("web.no_instance"))
			return
		}
		res, err := opts.Sync(r.Context())
		if err != nil {
			replyJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		replyJSON(w, http.StatusOK, res)
	}
}
