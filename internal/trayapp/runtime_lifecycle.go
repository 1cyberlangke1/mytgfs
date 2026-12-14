package trayapp

// 托盘与移动端生命周期钩子：前后台切换、空闲缓存回收、同步唤醒与传输通知同步。

import (
	"fmt"
	"strconv"

	"mytgfs/internal/push"
	"mytgfs/internal/vfs"
)

// onEnterBackground 在 Android 退后台时停掉跨 JNI 推送并回收空闲块缓存。
func (rt *trayRuntime) onEnterBackground() {
	rt.winVisible.Store(false)
	rt.pruneIdleCaches()
}

// onEnterForeground 在 Android 回前台时恢复推送（有积压则补推一次）并唤醒同步循环。
func (rt *trayRuntime) onEnterForeground() {
	if gateOnShow(&rt.winVisible, &rt.dirtyHidden) && rt.pushHub != nil {
		rt.pushHub.Publish(push.TopicStatus)
	}
	rt.wakeAllSync()
}

// pruneIdleCaches 在窗口隐藏、Android 退后台或空闲态触发各卷空闲块缓存回收。
func (rt *trayRuntime) pruneIdleCaches() {
	if rt.reg != nil {
		for _, tv := range rt.reg.Snapshot() {
			if tv.fsys != nil {
				pruneFSIdleCache(tv.fsys)
			}
		}
	}
	if rt.onIdlePrune != nil {
		rt.onIdlePrune()
	} else {
		defaultIdlePrune()
	}
}

// wakeAllSync 通知所有已挂载卷的自动同步协程立即复位退避并拉取一次差异。
func (rt *trayRuntime) wakeAllSync() {
	if rt.reg == nil {
		return
	}
	for _, tv := range rt.reg.Snapshot() {
		if tv.wake == nil {
			continue
		}
		select {
		case tv.wake <- struct{}{}:
		default:
		}
	}
}

// syncTransferNotifications 对比活跃传输快照并驱动通知调度器（默认关闭时 0 次底层调用）。
func (rt *trayRuntime) syncTransferNotifications() {
	if rt.notifyHub == nil || rt.reg == nil {
		return
	}
	curCfg := rt.appRoot.Config()
	completeOn := curCfg.TransferCompleteNotify()
	progressOn := curCfg.AndroidProgressNotify()
	if !completeOn && !progressOn {
		rt.notifyHub.UpdateProgress(0, "", "", 0)
		return
	}

	curUploads := make(map[string]string)
	curDownloads := make(map[string]string)
	var totalDone, totalSize int64
	activeCount := 0

	for _, tv := range rt.reg.Snapshot() {
		if tv.fsys == nil {
			continue
		}
		for _, tr := range tv.fsys.Transfers() {
			if tr.Kind == vfs.TransferStream {
				continue
			}
			key := tv.name + ":" + tr.Path
			curDownloads[key] = tr.Path
			activeCount++
			if tr.Total > 0 {
				totalDone += tr.Done
				totalSize += tr.Total
			}
		}
		if q := tv.fsys.Queue(); q != nil {
			for _, it := range q.ActiveUploads() {
				curUploads[tv.name+":"+strconv.FormatInt(it.ID, 10)] = it.Name
				activeCount++
				if it.Size > 0 {
					totalDone += it.Done
					totalSize += it.Size
				}
			}
		}
	}

	var finishedUploads, finishedDownloads []string
	rt.xferMu.Lock()
	for id, name := range rt.prevUploads {
		if _, still := curUploads[id]; !still {
			finishedUploads = append(finishedUploads, name)
		}
	}
	for key, name := range rt.prevDownloads {
		if _, still := curDownloads[key]; !still {
			finishedDownloads = append(finishedDownloads, name)
		}
	}
	rt.prevUploads = curUploads
	rt.prevDownloads = curDownloads
	rt.xferMu.Unlock()

	if completeOn {
		for _, name := range finishedUploads {
			rt.notifyHub.NotifyUploadComplete(name)
		}
		for _, name := range finishedDownloads {
			rt.notifyHub.NotifyDownloadComplete(name)
		}
	}

	if activeCount == 0 {
		rt.notifyHub.UpdateProgress(0, "", "", 0)
		return
	}
	pct := 0
	if totalSize > 0 {
		pct = int((totalDone * 100) / totalSize)
	}
	body := fmt.Sprintf("进行中 %d 项 · %d%%", activeCount, pct)
	rt.notifyHub.UpdateProgress(activeCount, "mytgfs 传输中", body, pct)
}
