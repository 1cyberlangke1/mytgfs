package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// Enqueue 持久化一条任务并唤醒工作协程。
//
// 输入：ctx；job 任务描述（Volume/Kind/Name/Payload 必填）
// 输出：任务 ID
// 预期：写库成功才返回；调用方可用 Wait 等待结果，也可直接返回
func (q *Queue) Enqueue(ctx context.Context, job Job) (int64, error) {
	if job.Volume == "" || job.Kind == "" {
		return 0, errors.New("queue: job needs volume and kind")
	}
	if err := q.checkCapacity(ctx); err != nil {
		return 0, err
	}
	now := nowUnix()
	res, err := q.db.ExecContext(ctx, `
INSERT INTO jobs(volume, kind, name, payload, state, attempt, err, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 0, '', ?, ?)`,
		job.Volume, job.Kind, job.Name, job.Payload, stateQueued, now, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	q.signal()
	q.changed()
	return id, nil
}

// EnqueueOnce 幂等入队：同卷同类型同名且参数相同的在跑任务只保留一条。
//
// 输入：ctx；job 任务描述
// 输出：任务 ID（已存在时返回已有 ID）
// 预期：启动恢复时 pending 账本与 jobs 表同时存在，靠它避免重复上传
func (q *Queue) EnqueueOnce(ctx context.Context, job Job) (int64, error) {
	if job.Volume == "" || job.Kind == "" {
		return 0, errors.New("queue: job needs volume and kind")
	}
	id, err := q.enqueueOnce(ctx, job)
	if err != nil {
		return 0, err
	}
	q.signal()
	q.changed()
	return id, nil
}

// enqueueOnce 在锁内完成查重与写入，避免并发下同一条任务插两次。
func (q *Queue) enqueueOnce(ctx context.Context, job Job) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var id int64
	err := q.db.QueryRowContext(ctx, `
SELECT id FROM jobs
WHERE volume = ? AND kind = ? AND name = ? AND payload = ? AND state IN (?, ?)
ORDER BY id LIMIT 1`,
		job.Volume, job.Kind, job.Name, job.Payload, stateQueued, stateRunning).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err := q.checkCapacity(ctx); err != nil {
		return 0, err
	}
	now := nowUnix()
	res, err := q.db.ExecContext(ctx, `
INSERT INTO jobs(volume, kind, name, payload, state, attempt, err, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 0, '', ?, ?)`,
		job.Volume, job.Kind, job.Name, job.Payload, stateQueued, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// checkCapacity 确认还能再收一条任务。
func (q *Queue) checkCapacity(ctx context.Context) error {
	var n int
	if err := q.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE state IN (?, ?)`,
		stateQueued, stateRunning).Scan(&n); err != nil {
		return err
	}
	if n >= maxPending {
		return ErrQueueFull
	}
	return nil
}

// ClearFinished 删除所有已结束（成功/失败/已取消）的任务记录。
func (q *Queue) ClearFinished(ctx context.Context) (int64, error) {
	res, err := q.db.ExecContext(ctx,
		`DELETE FROM jobs WHERE state IN (?, ?, ?)`, stateDone, stateFailed, stateCancelled)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	q.changed()
	return n, nil
}

// Cancel 取消一条排队中或执行中的任务。
func (q *Queue) Cancel(ctx context.Context, id int64) error {
	q.cancelMu.Lock()
	if fn, ok := q.cancels[id]; ok {
		q.cancelMu.Unlock()
		var state string
		if err := q.db.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, id).Scan(&state); err == nil {
			switch state {
			case stateDone, stateFailed, stateCancelled:
				return ErrJobFinished
			}
		}
		fn()
		return nil
	}
	q.cancelMu.Unlock()

	res, err := q.db.ExecContext(ctx, `
UPDATE jobs SET state = ?, err = '', updated_at = ? WHERE id = ? AND state = ?`,
		stateCancelled, nowUnix(), id, stateQueued)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		q.progMu.Lock()
		delete(q.progress, id)
		q.progMu.Unlock()
		q.changed()
		q.notifyDoneClose(id)
		return nil
	}

	var state string
	err = q.db.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, id).Scan(&state)
	isMissing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isMissing {
		return err
	}
	if isMissing {
		return ErrJobNotFound
	}
	if state != stateRunning {
		return ErrJobFinished
	}
	q.cancelMu.Lock()
	if fn, ok := q.cancels[id]; ok {
		q.cancelMu.Unlock()
		fn()
		return nil
	}
	q.cancelReq[id] = struct{}{}
	q.cancelMu.Unlock()
	return nil
}

// armCancel 登记执行中任务的取消函数。
func (q *Queue) armCancel(id int64, cancel context.CancelFunc) {
	q.cancelMu.Lock()
	q.cancels[id] = cancel
	pending := false
	if _, ok := q.cancelReq[id]; ok {
		pending = true
		delete(q.cancelReq, id)
	}
	q.cancelMu.Unlock()
	if pending {
		cancel()
	}
}

// disarmCancel 注销取消函数，避免表随任务数增长。
func (q *Queue) disarmCancel(id int64) {
	q.cancelMu.Lock()
	delete(q.cancels, id)
	delete(q.cancelReq, id)
	q.cancelMu.Unlock()
}

// Report 记录执行中任务的字节进度并推一次状态。
func (q *Queue) Report(id, done, size int64) {
	if id == 0 || size <= 0 {
		return
	}
	if done < 0 {
		done = 0
	}
	if done > size {
		done = size
	}
	q.progMu.Lock()
	prev, ok := q.progress[id]
	if ok && done < prev.done && prev.size == size {
		done = prev.done
	}
	q.progress[id] = progress{done: done, size: size}
	notify := done >= size || time.Since(q.progAt) >= progressGap
	if notify {
		q.progAt = time.Now()
	}
	q.progMu.Unlock()
	if notify {
		q.progressChanged()
	}
}

// progressOf 读取任务进度。
func (q *Queue) progressOf(id int64) (int64, int64) {
	q.progMu.Lock()
	p, ok := q.progress[id]
	q.progMu.Unlock()
	if !ok {
		return 0, 0
	}
	return p.done, p.size
}

// Snapshot 返回任务快照，最新的排在最前。
func (q *Queue) Snapshot() []Item {
	out := make([]Item, 0, 16)
	rows, err := q.db.Query(`
SELECT id, volume, kind, name, state, attempt, err FROM jobs
WHERE state IN (?, ?) ORDER BY id DESC`,
		stateQueued, stateRunning)
	if err != nil {
		return nil
	}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Volume, &it.Kind, &it.Name, &it.State, &it.Attempt, &it.Err); err != nil {
			rows.Close()
			return out
		}
		it.Done, it.Size = q.progressOf(it.ID)
		out = append(out, it)
	}
	rows.Close()

	hist, err := q.db.Query(`
SELECT id, volume, kind, name, state, attempt, err FROM jobs
WHERE state IN (?, ?, ?) ORDER BY id DESC LIMIT ?`,
		stateDone, stateFailed, stateCancelled, keepFinished)
	if err != nil {
		return out
	}
	defer hist.Close()
	for hist.Next() {
		var it Item
		if err := hist.Scan(&it.ID, &it.Volume, &it.Kind, &it.Name, &it.State, &it.Attempt, &it.Err); err != nil {
			return out
		}
		it.Done, it.Size = q.progressOf(it.ID)
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b Item) int { return cmp.Compare(b.ID, a.ID) })
	return out
}

// Pending 返回排队中或执行中的任务数。
func (q *Queue) Pending() int {
	var n int
	_ = q.db.QueryRow(
		`SELECT COUNT(*) FROM jobs WHERE state IN (?, ?)`,
		stateQueued, stateRunning).Scan(&n)
	return n
}

// PendingKind 返回指定类型排队中或执行中的任务数。
func (q *Queue) PendingKind(kind string) int {
	var n int
	_ = q.db.QueryRow(
		`SELECT COUNT(*) FROM jobs WHERE kind = ? AND state IN (?, ?)`,
		kind, stateQueued, stateRunning).Scan(&n)
	return n
}

// ActiveUploads 返回执行中的上传任务，附带内存里的字节进度。
func (q *Queue) ActiveUploads() []Item {
	rows, err := q.db.Query(
		`SELECT id, volume, kind, name, state, attempt, err FROM jobs
WHERE kind = ? AND state = ? ORDER BY id`,
		KindUpload, stateRunning)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Volume, &it.Kind, &it.Name, &it.State, &it.Attempt, &it.Err); err != nil {
			return out
		}
		it.Done, it.Size = q.progressOf(it.ID)
		out = append(out, it)
	}
	return out
}
