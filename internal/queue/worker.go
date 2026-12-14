package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"mytgfs/internal/i18n"
	"mytgfs/internal/telegramstore"
)

// maxConnRetries 是传输层被掐断后的最大自动重试次数。
var maxConnRetries = 10

// loop 是单个工作协程：领任务、执行、重试。
func (q *Queue) loop(ctx context.Context, wake chan struct{}) {
	for {
		if ctx.Err() != nil {
			return
		}
		job, ok, err := q.claim(ctx)
		if err != nil {
			slog.Warn(i18n.T("log.queue_claim_failed", err), "err", err)
			if !sleep(ctx, minBackoff) {
				return
			}
			continue
		}
		if !ok {
			select {
			case <-wake:
			case <-ctx.Done():
				return
			}
			continue
		}
		q.changed()
		q.run(ctx, job)
	}
}

// claim 领取一条任务。
//
// 预期：同卷元数据操作互斥；同卷上传最多 uploadLane 个并行；
// 扫描排队任务时不设硬性条数截断，避免单卷堆积造成跨卷队头阻塞；
// 先读轻量列 (id, volume, kind) 筛出可调度任务后再按主键回表读 payload，
// 避免满载卷积压时拷贝大量无用 payload。
func (q *Queue) claim(ctx context.Context) (Job, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	rows, err := q.db.QueryContext(ctx,
		`SELECT volume, kind, COUNT(*) FROM jobs WHERE state = ? GROUP BY volume, kind`, stateRunning)
	if err != nil {
		return Job{}, false, err
	}
	running := make(map[string]int)
	uploading := make(map[string]int)
	for rows.Next() {
		var vol, kind string
		var n int
		if err := rows.Scan(&vol, &kind, &n); err != nil {
			rows.Close()
			return Job{}, false, err
		}
		running[vol] += n
		if kind == KindUpload {
			uploading[vol] = n
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Job{}, false, err
	}
	rows.Close()

	cands, err := q.db.QueryContext(ctx,
		`SELECT id, volume, kind FROM jobs WHERE state = ? ORDER BY id`,
		stateQueued)
	if err != nil {
		return Job{}, false, err
	}
	var candID int64
	var candVol, candKind string
	found := false
	for cands.Next() {
		var id int64
		var vol, kind string
		if err := cands.Scan(&id, &vol, &kind); err != nil {
			cands.Close()
			return Job{}, false, err
		}
		busy := running[vol]
		if kind == KindUpload {
			// 同卷有非上传任务在跑时不插队；上传数量没到上限就让位
			if busy > uploading[vol] || uploading[vol] >= uploadLane {
				continue
			}
		} else if busy > 0 {
			continue
		}
		candID, candVol, candKind, found = id, vol, kind, true
		break
	}
	if err := cands.Err(); err != nil {
		cands.Close()
		return Job{}, false, err
	}
	cands.Close()
	if !found {
		return Job{}, false, nil
	}

	job := Job{ID: candID, Volume: candVol, Kind: candKind}
	if err := q.db.QueryRowContext(ctx,
		`SELECT name, payload, attempt FROM jobs WHERE id = ? AND state = ?`,
		job.ID, stateQueued).Scan(&job.Name, &job.Payload, &job.Attempt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, false, nil
		}
		return Job{}, false, err
	}

	res, err := q.db.ExecContext(ctx,
		`UPDATE jobs SET state = ?, attempt = attempt + 1, updated_at = ? WHERE id = ? AND state = ?`,
		stateRunning, nowUnix(), job.ID, stateQueued)
	if err != nil {
		return Job{}, false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Job{}, false, nil
	}
	job.Attempt++
	return job, true, nil
}

// run 执行任务并按需重试。
func (q *Queue) run(ctx context.Context, job Job) {
	q.mu.RLock()
	handler := q.handler
	q.mu.RUnlock()
	if handler == nil {
		q.finish(job.ID, errors.New(i18n.T("err.queue_no_handler")))
		return
	}
	// 任务作用域 ctx：用户主动取消带 ErrJobCancelled 原因，与进程停机取消隔离
	jobCtx, cancelJob := context.WithCancelCause(ctx)
	q.armCancel(job.ID, func() { cancelJob(ErrJobCancelled) })
	defer q.disarmCancel(job.ID)
	defer cancelJob(nil)

	connRetries := 0
	for {
		err := handler(jobCtx, job)
		if err == nil {
			q.finish(job.ID, nil)
			return
		}
		// 用户主动取消：落 cancelled 终态，不重试也不留 running 等重启重排
		if IsCancelled(jobCtx) {
			q.finishCancelled(job.ID)
			return
		}
		// 进程退出导致的中断：不判失败也不落 cancelled，留给下次启动重排
		if ctx.Err() != nil {
			return
		}
		retryable := Retryable(err)
		if !retryable {
			if !isConnInterrupted(err) {
				if telegramstore.IsChannelUnavailable(err) {
					q.finish(job.ID, err)
				} else {
					q.finish(job.ID, telegramstore.DescribeError(err))
				}
				return
			}
			connRetries++
			if connRetries > maxConnRetries {
				q.finish(job.ID, fmt.Errorf("%s: %w", i18n.T("err.queue_conn_lost"), err))
				return
			}
		}
		wait := backoff(job.Attempt)
		if !retryable {
			wait = backoff(connRetries)
		}
		if d, ok := RetryAfter(err); ok {
			wait = d + time.Second
		}
		slog.Debug(i18n.T("log.queue_retry", job.Name, job.Attempt, err), "task", job.Name, "kind", job.Kind)
		if !sleep(jobCtx, wait) {
			if IsCancelled(jobCtx) {
				q.finishCancelled(job.ID)
			}
			return
		}
		job.Attempt++
		q.bump(job.ID, job.Attempt)
	}
}

// bump 更新尝试次数，让面板能看到重试进度。
func (q *Queue) bump(id int64, attempt int) {
	_, _ = q.db.Exec(
		`UPDATE jobs SET attempt = ?, updated_at = ? WHERE id = ? AND state = ?`,
		attempt, nowUnix(), id, stateRunning)
}

// finish 记录结果并清理过旧的历史。
func (q *Queue) finish(id int64, err error) {
	state, msg := stateDone, ""
	if err != nil {
		state, msg = stateFailed, err.Error()
	}
	q.finishState(id, state, msg)
}

// finishCancelled 把任务落成「已取消」终态。
func (q *Queue) finishCancelled(id int64) {
	q.finishState(id, stateCancelled, "")
}

// finishState 写入终态、裁剪历史、推送状态并唤醒等待者。
//
// 终态更新与历史裁剪合并在同一个事务内，按边界 ID 范围删除替代全量 NOT IN。
func (q *Queue) finishState(id int64, state, msg string) {
	tx, err := q.db.Begin()
	if err != nil {
		slog.Warn(i18n.T("log.queue_finish_failed", err), "err", err)
		return
	}
	if _, uerr := tx.Exec(
		`UPDATE jobs SET state = ?, err = ?, updated_at = ? WHERE id = ?`,
		state, msg, nowUnix(), id); uerr != nil {
		_ = tx.Rollback()
		slog.Warn(i18n.T("log.queue_finish_failed", uerr), "err", uerr)
		return
	}
	// 取第 keepFinished+1 条最新终态记录的 id 作为边界，按范围删除旧记录；
	// 不足 keepFinished 条时返回 ErrNoRows，跳过 DELETE。
	var cutoff int64
	if serr := tx.QueryRow(
		`SELECT id FROM jobs WHERE state IN (?, ?, ?) ORDER BY id DESC LIMIT 1 OFFSET ?`,
		stateDone, stateFailed, stateCancelled, keepFinished).Scan(&cutoff); serr == nil {
		_, _ = tx.Exec(
			`DELETE FROM jobs WHERE state IN (?, ?, ?) AND id <= ?`,
			stateDone, stateFailed, stateCancelled, cutoff)
	}
	if cerr := tx.Commit(); cerr != nil {
		_ = tx.Rollback()
		slog.Warn(i18n.T("log.queue_finish_failed", cerr), "err", cerr)
		return
	}
	q.disarmCancel(id)
	q.changed()
	q.progMu.Lock()
	delete(q.progress, id)
	q.progMu.Unlock()
	q.signal()
	q.notifyDoneClose(id)
}
