package index

// 本地 SQLite 物化索引。
//
// 索引是可丢弃缓存：删除后可由 Telegram 消息重建。
// 远端目录信息在节点表里（见 nodes.go），这里放待补传账本、路径搜索与状态游标。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"time"
)

// SearchHit 是递归搜索命中的一条记录。
type SearchHit struct {
	Path  string
	IsDir bool
	Size  int64
	Mtime int64
}

// MetaKeyChannelPts 是频道 pts 游标在 meta 表里的键名。
const MetaKeyChannelPts = "channel_pts"

// MetaKeyChannelID 是索引当前对应频道 id 的键名。
//
// 索引文件按卷名命名，卷换了频道（改 chat_id / 同名重建）时
// 旧节点与 pts 游标都不再有效，必须清空后按新频道重建。
const MetaKeyChannelID = "channel_id"

// Index 是本地 SQLite 物化索引。
type Index struct {
	db *sql.DB
	// isFile 标记是否为文件库；内存库每连接独立且无 WAL 文件，关闭时无需检查点。
	isFile bool
	// rev 是节点表提交的单调递增版本号，供上层缓存做 O(1) 变更判定。
	rev atomic.Uint64
}

// Rev 返回节点表的单调写版本号；每次节点写事务或变更提交后递增。
func (i *Index) Rev() uint64 {
	return i.rev.Load()
}

// schema 是索引里与节点无关的表。
const schema = `
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS pending (
	path TEXT PRIMARY KEY,
	temp TEXT NOT NULL,
	size INTEGER NOT NULL,
	mtime INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS pending_done (
	path TEXT PRIMARY KEY,
	message_id INTEGER NOT NULL,
	document_id INTEGER NOT NULL,
	access_hash INTEGER NOT NULL,
	file_reference BLOB,
	size INTEGER NOT NULL,
	sha256 TEXT NOT NULL DEFAULT '',
	mtime INTEGER NOT NULL
);
`

// Open 打开或创建索引文件。
//
// 输入：path 为文件路径或 ":memory:"
// 输出：已建表并完成节点表初始化的索引句柄；失败返回 error
// 预期：文件库走连接池上限 4、空闲 1、空闲存活 2 分钟（WASM 每连接独立线性内存，
// 少留空闲连接省内存）；内存库限单连接保证同一逻辑库
func Open(path string) (*Index, error) {
	dsn := path
	if path != ":memory:" {
		dsn = dsnFor(path)
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		// 内存库每个连接独立，限制单连接保证同一个库
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(4)
		db.SetMaxIdleConns(1)
		db.SetConnMaxIdleTime(2 * time.Minute)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	idx := &Index{db: db, isFile: path != ":memory:"}
	if err := idx.ensureNodes(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return idx, nil
}

// OpenMemory 打开内存索引（测试用）。
func OpenMemory() (*Index, error) {
	return Open(":memory:")
}

// PendingUpload 是一条已写入临时文件、但还没成功上传的记录。
type PendingUpload struct {
	Path  string
	Temp  string
	Size  int64
	Mtime int64
}

// PutPending 记录一条待补传的写入。
func (i *Index) PutPending(ctx context.Context, p PendingUpload) error {
	_, err := i.db.ExecContext(ctx, `
INSERT INTO pending(path, temp, size, mtime) VALUES(?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	temp = excluded.temp,
	size = excluded.size,
	mtime = excluded.mtime`,
		p.Path, p.Temp, p.Size, p.Mtime)
	return err
}

// DeletePending 删除一条待补传记录。
func (i *Index) DeletePending(ctx context.Context, path string) error {
	_, err := i.db.ExecContext(ctx, `DELETE FROM pending WHERE path = ?`, path)
	return err
}

// ListPending 列出全部待补传记录，按 mtime 升序。
func (i *Index) ListPending(ctx context.Context) ([]PendingUpload, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT path, temp, size, mtime FROM pending ORDER BY mtime`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingUpload
	for rows.Next() {
		var p PendingUpload
		if err := rows.Scan(&p.Path, &p.Temp, &p.Size, &p.Mtime); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Close 关闭索引。
//
// 输入：无
// 输出：底层连接池关闭的 error
// 预期：文件库关闭前先尽力执行 wal_checkpoint(TRUNCATE) 并忽略其错误，
// 把 WAL 截断回收，避免退出后遗留大体积 -wal 文件；检查点失败不阻断关闭
func (i *Index) Close() error {
	if i.isFile {
		_, _ = i.db.ExecContext(context.Background(), `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	return i.db.Close()
}

// DB 返回底层连接，供同一进程内的持久化队列共用。
//
// 输入：无
// 输出：*sql.DB；调用方不得关闭
// 预期：队列与索引共用一个库，任务与节点写入相互可见
func (i *Index) DB() *sql.DB { return i.db }

// PendingDone 是一条「已经上传成功、但还没写进节点表」的记录。
type PendingDone struct {
	Path          string
	MessageID     int
	DocumentID    int64
	AccessHash    int64
	FileReference []byte
	Size          int64
	Sha256        string
	Mtime         int64
}

// PutPendingDone 记录一条已上传待索引的提交。
func (i *Index) PutPendingDone(ctx context.Context, p PendingDone) error {
	_, err := i.db.ExecContext(ctx, `
INSERT INTO pending_done(path, message_id, document_id, access_hash, file_reference, size, sha256, mtime)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	message_id = excluded.message_id,
	document_id = excluded.document_id,
	access_hash = excluded.access_hash,
	file_reference = excluded.file_reference,
	size = excluded.size,
	sha256 = excluded.sha256,
	mtime = excluded.mtime`,
		p.Path, p.MessageID, p.DocumentID, p.AccessHash, p.FileReference, p.Size, p.Sha256, p.Mtime)
	return err
}

// GetPendingDone 读取某路径的已上传待索引记录。
func (i *Index) GetPendingDone(ctx context.Context, path string) (PendingDone, bool, error) {
	row := i.db.QueryRowContext(ctx, `
SELECT path, message_id, document_id, access_hash, file_reference, size, sha256, mtime
FROM pending_done WHERE path = ?`, path)
	var p PendingDone
	err := row.Scan(&p.Path, &p.MessageID, &p.DocumentID, &p.AccessHash, &p.FileReference, &p.Size, &p.Sha256, &p.Mtime)
	if errors.Is(err, sql.ErrNoRows) {
		return PendingDone{}, false, nil
	}
	if err != nil {
		return PendingDone{}, false, err
	}
	return p, true, nil
}

// DeletePendingDone 删除一条已上传待索引记录。
func (i *Index) DeletePendingDone(ctx context.Context, path string) error {
	_, err := i.db.ExecContext(ctx, `DELETE FROM pending_done WHERE path = ?`, path)
	return err
}

// ClearPendingDone 清空已上传待索引账本。
//
// 输入：ctx
// 输出：error
// 预期：账本记的是上一个频道的消息号，换频道后继续用会把别的频道的消息
// 登记成本地节点，必须一并清掉
func (i *Index) ClearPendingDone(ctx context.Context) error {
	_, err := i.db.ExecContext(ctx, `DELETE FROM pending_done`)
	return err
}

// FindContent 在整个卷里查找内容相同的文件，用于引用复用。
//
// 输入：dir 写入方所在目录（同目录优先）；size 字节数；sha 内容摘要
// 输出：命中的节点、是否存在、error
// 预期：sha 为空时判定未命中；先同目录，再按消息号从新到旧
func (i *Index) FindContent(ctx context.Context, dir string, size int64, sha string) (Node, bool, error) {
	if sha == "" {
		return Node{}, false, nil
	}
	base := cleanPath(dir)
	lo, hi := pathPrefixRange(subtreePrefix(base))
	row := i.db.QueryRowContext(ctx, `
SELECT `+nodeColumns+`
FROM nodes
WHERE is_dir = 0 AND size = ? AND sha256 = ?
ORDER BY CASE WHEN path = ? OR (path >= ? AND path < ?) THEN 0 ELSE 1 END, id DESC
LIMIT 1`, size, sha, base, lo, hi)
	n, err := scanNode(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, err
	}
	return n, true, nil
}

// CountRefs 统计某个 document 还有多少条路径在引用。
func (i *Index) CountRefs(ctx context.Context, documentID int64) (int, error) {
	if documentID == 0 {
		return 0, nil
	}
	var n int
	err := i.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE is_dir = 0 AND document_id = ?`, documentID).Scan(&n)
	return n, err
}

// Stats 是卷内节点的一次性聚合结果。
type Stats struct {
	// Files 是文件条数（is_dir = 0）。
	Files int
	// Dirs 是目录条数（is_dir <> 0）。
	Dirs int
	// Nodes 是节点总数（含目录），等于 Files + Dirs。
	Nodes int
	// Used 是所有文件大小合计（字节），不含目录 size。
	Used int64
}

// Stats 一次聚合出文件数、目录数、节点总数与已用字节。
//
// 输入：ctx
// 输出：聚合结果；error
// 预期：单条 GROUP BY 查询走 idx_nodes_stats 覆盖索引（is_dir, size），
// 调用方需要多项指标时只查一次，不再逐项 CountFiles+Used+CountNodes 往返。
// 空卷时各行缺失，结果全为零值（不是错误）。
func (i *Index) Stats(ctx context.Context) (Stats, error) {
	rows, err := i.db.QueryContext(ctx, `
SELECT is_dir, COUNT(*), COALESCE(SUM(size), 0) FROM nodes GROUP BY is_dir`)
	if err != nil {
		return Stats{}, err
	}
	defer rows.Close()
	var st Stats
	for rows.Next() {
		var isDir, n int
		var sum int64
		if err := rows.Scan(&isDir, &n, &sum); err != nil {
			return Stats{}, err
		}
		if isDir == 0 {
			st.Files, st.Used = n, sum
		} else {
			st.Dirs = n
		}
	}
	if err := rows.Err(); err != nil {
		return Stats{}, err
	}
	st.Nodes = st.Files + st.Dirs
	return st, nil
}

// CountFiles 返回索引里的文件条数。
func (i *Index) CountFiles(ctx context.Context) (int, error) {
	st, err := i.Stats(ctx)
	if err != nil {
		return 0, err
	}
	return st.Files, nil
}

// CountNodes 返回索引里的节点总数（含目录）。
//
// 输入：ctx
// 输出：节点数；error
// 预期：用于判断「索引是否为空卷」——只有空目录的卷也算已有内容，
// 不能因为 CountFiles 为 0 就在每次启动时全量重建
func (i *Index) CountNodes(ctx context.Context) (int, error) {
	st, err := i.Stats(ctx)
	if err != nil {
		return 0, err
	}
	return st.Nodes, nil
}

// Used 返回索引里所有文件大小合计。
func (i *Index) Used(ctx context.Context) (int64, error) {
	st, err := i.Stats(ctx)
	if err != nil {
		return 0, err
	}
	return st.Used, nil
}

// defaultSearchLimit 是搜索默认返回的最大命中数。
const defaultSearchLimit = 500

// Search 在 dir 子树里按名字子串查找文件与目录。
//
// 输入：dir 起点目录；query 大小写不敏感子串；limit 最大命中数（<=0 用默认值）
// 输出：命中项，目录在前、同类型按路径升序
// 预期：只匹配最后一段名字；query 为空返回空结果
func (i *Index) Search(ctx context.Context, dir, query string, limit int) ([]SearchHit, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	// 过滤下推到 SQL：根目录搜索等于全表读，先 ListPrefix 再逐条 contains
	// 在几万节点的卷上要把整棵子树拉进内存
	pattern := "%" + escapeLike(q) + "%"
	base := cleanPath(dir)
	var (
		rows *sql.Rows
		err  error
	)
	const cols = `SELECT path, is_dir, size, mtime FROM nodes`
	if base == "/" {
		rows, err = i.db.QueryContext(ctx, cols+`
WHERE lower(name) LIKE ? ESCAPE '\'
ORDER BY is_dir DESC, path ASC LIMIT ?`, pattern, limit)
	} else {
		lo, hi := pathPrefixRange(subtreePrefix(base))
		rows, err = i.db.QueryContext(ctx, cols+`
WHERE path >= ? AND path < ? AND lower(name) LIKE ? ESCAPE '\'
ORDER BY is_dir DESC, path ASC LIMIT ?`, lo, hi, pattern, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SearchHit, 0, 16)
	for rows.Next() {
		var hit SearchHit
		if err := rows.Scan(&hit.Path, &hit.IsDir, &hit.Size, &hit.Mtime); err != nil {
			return nil, err
		}
		out = append(out, hit)
	}
	return out, rows.Err()
}

// escapeLike 转义 SQL LIKE 的通配符。
//
// 输入：用户输入的子串
// 输出：可安全放进 `LIKE ? ESCAPE '\'` 的模式
// 预期：名字里的 % 与 _ 按字面匹配，而不是当通配符
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	return strings.ReplaceAll(s, "_", `\_`)
}

// ListPrefix 返回目录子树的全部节点（不含目录自己）。
//
// 输入：dir 目录路径
// 输出：轻量文件与目录节点（FileReference 与 Thumb 为 nil，见 nodeColumnsLight），按路径升序
// 预期：根目录 "/" 返回整棵树；子树用 path 范围谓词命中 idx_nodes_path，
// 与旧 substr 前缀匹配等价，但能走索引范围扫描而非全表过滤
func (i *Index) ListPrefix(ctx context.Context, dir string) ([]Node, error) {
	base := cleanPath(dir)
	var (
		rows *sql.Rows
		err  error
	)
	if base == "/" {
		rows, err = i.db.QueryContext(ctx, `SELECT `+nodeColumnsLight+` FROM nodes ORDER BY path`)
	} else {
		lo, hi := pathPrefixRange(subtreePrefix(base))
		rows, err = i.db.QueryContext(ctx, `SELECT `+nodeColumnsLight+`
FROM nodes WHERE path >= ? AND path < ? ORDER BY path`, lo, hi)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectNodesLight(rows)
}

// PathByMessageID 按消息号查路径。
//
// 输入：messageID 频道消息 ID
// 输出：路径、是否存在、error
func (i *Index) PathByMessageID(ctx context.Context, messageID int) (string, bool, error) {
	if messageID <= 0 {
		return "", false, nil
	}
	var p string
	err := i.db.QueryRowContext(ctx, `SELECT path FROM nodes WHERE id = ? LIMIT 1`, messageID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return p, true, nil
}

// GetMeta 读取一条持久化的整数状态。
func (i *Index) GetMeta(ctx context.Context, key string) (int64, bool, error) {
	var v int64
	err := i.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}

// PutMeta 写入一条持久化的整数状态。
// PutMeta 写入一个数值键。
func (i *Index) PutMeta(ctx context.Context, key string, value int64) error {
	_, err := i.db.ExecContext(ctx, `
INSERT INTO meta(key, value) VALUES(?, ?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// DeleteMeta 删除一个键。
//
// 输入：key 键名
// 输出：error
// 预期：键不存在时也返回 nil，调用方可以幂等清理
func (i *Index) DeleteMeta(ctx context.Context, key string) error {
	_, err := i.db.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, key)
	return err
}
