package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo"
	_ "modernc.org/sqlite"
	"time"
)

func encode(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		panic(e)
	}
	return string(b)
}
func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 PRAGMA journal_mode=WAL;
 CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY,data TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS nodes(ip TEXT PRIMARY KEY,data TEXT NOT NULL,state TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS policies(id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL UNIQUE,data TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS runtime_logs(id INTEGER PRIMARY KEY,at INTEGER NOT NULL,line TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS runtime_time ON runtime_logs(at);
 CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY,ip TEXT,kind TEXT,at INTEGER,data TEXT);
 CREATE INDEX IF NOT EXISTS event_time ON events(at);
 CREATE INDEX IF NOT EXISTS event_kind ON events(kind,at);
 CREATE TABLE IF NOT EXISTS outbox(id INTEGER PRIMARY KEY,channel TEXT,kind TEXT,due INTEGER,attempt INTEGER,data TEXT);
 CREATE TABLE IF NOT EXISTS coverage(id INTEGER PRIMARY KEY, start INTEGER, stop INTEGER);
 CREATE TABLE IF NOT EXISTS gateway_gaps(id INTEGER PRIMARY KEY, start INTEGER, stop INTEGER);
 CREATE TABLE IF NOT EXISTS reports(slot TEXT PRIMARY KEY,at INTEGER);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// 外观独立于监控策略，避免保存策略时覆盖用户刚切换的主题。
const themeSettingID = 2

func loadTheme(db *sql.DB) (mygo.ThemeSource, error) {
	var source mygo.ThemeSource
	err := db.QueryRow("SELECT data FROM settings WHERE id=?", themeSettingID).Scan(&source)
	if err == sql.ErrNoRows {
		return mygo.ThemeSystem, nil
	}
	return source, err
}

func saveTheme(db *sql.DB, source mygo.ThemeSource) error {
	_, err := db.Exec("INSERT OR REPLACE INTO settings(id,data) VALUES(?,?)", themeSettingID, source)
	return err
}

func transaction(db *sql.DB, f func(*sql.Tx) error) error {
	tx, e := db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = f(tx); e != nil {
		return e
	}
	return tx.Commit()
}
func (m *Monitor) load() error {
	// 每次启动都等待手动开启监控，节点各自的启停配置仍从数据库恢复。
	m.paused = true
	m.wake = make(chan struct{}, 1)
	m.notify = make(chan struct{}, 1)
	m.probeFn = probe
	m.dirty = true
	m.cfg = defaults()
	var raw string
	err := m.db.QueryRow("SELECT data FROM settings WHERE id=1").Scan(&raw)
	if err == nil {
		// 旧版 Workers 为固定并发，两个地址列表均默认启用。
		m.cfg.PerCPU = false
		settings := struct {
			*Config
			Hooks, WeCom, Gateways string
		}{Config: &m.cfg}
		if err = json.Unmarshal([]byte(raw), &settings); err != nil {
			return err
		}
		if old := parts(settings.Gateways); len(old) == 1 && validateGateway(old[0]) == nil {
			m.cfg.Gateway = old[0]
		} else if len(old) > 0 {
			m.legacyGateways = settings.Gateways
		}
		for _, address := range parts(settings.Hooks + " " + settings.WeCom) {
			m.cfg.Webhooks = append(m.cfg.Webhooks, endpoint{URL: address, Enabled: true})
		}
	} else if err != sql.ErrNoRows {
		return err
	}
	if err = m.cfg.valid(); err != nil {
		return err
	}
	m.level.Set(logLevels[m.cfg.LogLevel])
	var start int64
	if err = m.db.QueryRow("SELECT start FROM gateway_gaps WHERE stop IS NULL").Scan(&start); err == nil {
		m.gate.since = time.UnixMilli(start)
	} else if err != sql.ErrNoRows {
		return err
	}
	if err = m.loadPolicies(); err != nil {
		return err
	}
	rows, err := m.db.Query("SELECT data,state FROM nodes")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b string
		var n Node
		var s State
		if err = rows.Scan(&a, &b); err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(a), &n); err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(b), &s); err != nil {
			return err
		}
		if _, ok := m.policies[n.PolicyID]; !ok {
			return fmt.Errorf("节点 %s 绑定的策略不存在", n.IP)
		}
		m.add(n, s)
	}
	return rows.Err()
}
func (m *Monitor) configure(c Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := c.valid(); err != nil {
		return err
	}
	changed := m.cfg.Gateway != c.Gateway
	now := time.Now()
	if err := transaction(m.db, func(tx *sql.Tx) error {
		if changed && !m.gate.since.IsZero() {
			if err := m.closeGap(tx, now); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT OR REPLACE INTO settings VALUES(1,?)", encode(c))
		return err
	}); err != nil {
		return err
	}
	if changed {
		m.applyGap(now)
		m.gate = gatewayState{}
		m.epoch++
		m.fullScan()
	} else if c.GatewayRetry != m.cfg.GatewayRetry && !m.gate.since.IsZero() {
		m.gate.next = time.Time{}
	}
	m.legacyGateways = ""
	m.cfg = c
	m.level.Set(logLevels[c.LogLevel])
	if changed {
		m.trackCoverage(now)
	}
	wake(m.wake)
	wake(m.notify)
	m.dirty = true
	return nil
}

// CSV 只新增，编辑时保留同地址节点的断网周期。
func (m *Monitor) change(old string, ns []Node) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	for i := range ns {
		n := &ns[i]
		if e := n.normalize(); e != nil {
			return e
		}
		if seen[n.IP] || n.IP != old && m.nodes[n.IP] != nil {
			return fmt.Errorf("重复 IP %s，未写入任何节点", n.IP)
		}
		seen[n.IP] = true
		if _, ok := m.policies[n.PolicyID]; !ok {
			return fmt.Errorf("所选策略已不存在，请重新选择")
		}
	}
	state := State{Status: up}
	if old != "" && seen[old] {
		state = m.nodes[old].State
	}
	e := transaction(m.db, func(tx *sql.Tx) error {
		if old != "" {
			if _, e := tx.Exec("DELETE FROM nodes WHERE ip=?", old); e != nil {
				return e
			}
		}
		for _, n := range ns {
			if _, e := tx.Exec("INSERT INTO nodes VALUES(?,?,?)", n.IP, encode(n), encode(state)); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return e
	}
	if old != "" {
		m.remove(old)
	}
	for _, n := range ns {
		m.add(n, state)
	}
	wake(m.wake)
	m.dirty = true
	return nil
}

func (m *Monitor) deleteNodes(selected map[string]bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(selected) == 0 {
		return fmt.Errorf("请选择要删除的节点")
	}
	err := transaction(m.db, func(tx *sql.Tx) error {
		stmt, err := tx.Prepare("DELETE FROM nodes WHERE ip=?")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for ip := range selected {
			res, err := stmt.Exec(ip)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 || m.nodes[ip] == nil {
				return fmt.Errorf("节点 %s 已不存在，请重新选择", ip)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for ip := range selected {
		m.remove(ip)
	}
	m.dirty = true
	wake(m.wake)
	return nil
}

func (m *Monitor) setEnabled(selected map[string]bool, enabled bool) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var changes []Node
	for ip := range selected {
		t := m.nodes[ip]
		if t == nil {
			return 0, fmt.Errorf("节点 %s 已不存在，请重新选择", ip)
		}
		if t.Enabled != enabled {
			n := t.Node
			n.Enabled = enabled
			changes = append(changes, n)
		}
	}
	if len(changes) == 0 {
		return 0, nil
	}
	err := transaction(m.db, func(tx *sql.Tx) error {
		stmt, err := tx.Prepare("UPDATE nodes SET data=? WHERE ip=?")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, n := range changes {
			if _, err := stmt.Exec(encode(n), n.IP); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	// 提交后替换调度对象，让 complete 忽略启停前仍在途的探测结果。
	for _, n := range changes {
		state := m.nodes[n.IP].State
		m.remove(n.IP)
		m.add(n, state)
	}
	m.dirty = true
	wake(m.wake)
	return len(changes), nil
}

func (m *Monitor) save(t *target, s State, ev Event) error {
	return transaction(m.db, func(tx *sql.Tx) error {
		if s != t.State {
			if _, e := tx.Exec("UPDATE nodes SET state=? WHERE ip=?", encode(s), t.IP); e != nil {
				return e
			}
		}
		if ev.Kind == "" {
			return nil
		}
		ev.IP, ev.Name, ev.Port = t.IP, t.Name, t.Port
		if _, e := tx.Exec("INSERT INTO events(ip,kind,at,data) VALUES(?,?,?,?)", ev.IP, ev.Kind, ev.At.Unix(), encode(ev)); e != nil {
			return e
		}
		switch ev.Kind {
		case outage, recovery, reminder:
			return enqueue(tx, m.cfg, ev)
		}
		return nil
	})
}

const logPageSize = 100

type logPage struct {
	Rows                 []Event
	Number, Pages, Total int
}

func eventFilter(kind, q string, from, to int64) (string, []any) {
	filter := " FROM events WHERE at>=? AND at<?"
	args := []any{from, to}
	if kind != "" {
		filter += " AND kind=?"
		args = append(args, kind)
	}
	if q != "" {
		filter += " AND instr(lower(data),lower(?))>0"
		args = append(args, q)
	}
	return filter, args
}

func history(db *sql.DB, kind, q string, from, to int64, page int) (logPage, error) {
	filter, args := eventFilter(kind, q, from, to)
	var out logPage
	// 计数和分页读取使用同一快照，避免新增或清理日志时页数与内容不一致。
	err := transaction(db, func(tx *sql.Tx) error {
		if err := tx.QueryRow("SELECT count(*)"+filter, args...).Scan(&out.Total); err != nil {
			return err
		}
		if out.Total == 0 {
			return nil
		}
		out.Pages = (out.Total-1)/logPageSize + 1
		out.Number = min(max(1, page), out.Pages)
		rows, err := tx.Query("SELECT data"+filter+" ORDER BY at DESC,id DESC LIMIT ? OFFSET ?", append(args, logPageSize, (out.Number-1)*logPageSize)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			var ev Event
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(raw), &ev); err != nil {
				return err
			}
			out.Rows = append(out.Rows, ev)
		}
		return rows.Err()
	})
	return out, err
}
func cleanup(db *sql.DB, c Config, now time.Time) error {
	for _, q := range []struct {
		table, cond string
		days        int
	}{
		{"events", "kind='JITTER' AND ", c.JitterDays},
		{"events", "kind<>'JITTER' AND ", c.EventDays},
		{"runtime_logs", "", c.LogDays},
	} {
		for {
			res, e := db.Exec("DELETE FROM "+q.table+" WHERE id IN (SELECT id FROM "+q.table+" WHERE "+q.cond+"at<? LIMIT 500)", now.AddDate(0, 0, -q.days).Unix())
			if e != nil {
				return e
			}
			if n, _ := res.RowsAffected(); n < 500 {
				break
			}
		}
	}
	for _, table := range []string{"coverage", "gateway_gaps"} {
		if _, err := db.Exec("DELETE FROM "+table+" WHERE stop<?", now.AddDate(0, 0, -max(2, c.EventDays)).UnixMilli()); err != nil {
			return err
		}
	}
	_, e := db.Exec("DELETE FROM reports WHERE at<?", now.AddDate(0, 0, -c.EventDays).Unix())
	return e
}
