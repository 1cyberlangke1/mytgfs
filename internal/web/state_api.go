package web

// 状态快照与同步接口：/api/state、/api/progress、/api/sync。

import (
	"net/http"
	"strings"
	"sync"

	"mytgfs/internal/i18n"
	"mytgfs/internal/queue"
	"mytgfs/internal/vfs"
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

// handleAPIProgress 返回轻量内存传输进度：仅包含 transfers、queue 与 downloadTasks。
//
// 输入：GET /api/progress
// 输出：JSON {"transfers","queue","downloadTasks"}
// 预期：不调 os.ReadDir 扫下载目录，不查卷 stats/CoverVersion/Title，适合高频进度刷新
func handleAPIProgress(api *filesAPI, dl *downloadStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			replyJSONError(w, http.StatusMethodNotAllowed, i18n.T("err.web_method"))
			return
		}
		transfers := make([]vfs.Transfer, 0)
		queued := make([]queue.Item, 0)
		if api != nil && api.volumes != nil {
			for _, vol := range api.volumes() {
				m, ok := api.lookup(vol)
				if !ok {
					continue
				}
				if ts, ok := m.(interface{ Transfers() []vfs.Transfer }); ok {
					prefix := vol + ":"
					for _, t := range ts.Transfers() {
						if !strings.HasPrefix(t.Path, prefix) {
							t.Path = prefix + t.Path
						}
						transfers = append(transfers, t)
					}
				}
				if qs, ok := m.(interface{ QueueSnapshot() []queue.Item }); ok {
					queued = append(queued, qs.QueueSnapshot()...)
				}
			}
		}
		tasks := dl.Tasks()
		replyJSON(w, http.StatusOK, map[string]any{
			"transfers":     transfers,
			"queue":         queued,
			"downloadTasks": tasks,
		})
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
