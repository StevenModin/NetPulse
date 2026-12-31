package main

import (
	"container/heap"
	"database/sql"
	"fmt"
	"log/slog"
	"time"
)

const (
	gatewayDown = "GATEWAY_DOWN"
	gatewayUp   = "GATEWAY_UP"
)

func validateGateway(ip string) error {
	n := Node{IP: ip}
	if n.normalize() != nil {
		return fmt.Errorf("请填写单个有效的网关 IP 地址")
	}
	return nil
}

type gatewayState struct {
	ready                               bool
	failures, successes                 int
	firstFailure, since, next, verified time.Time
	fault                               string
}

func (m *Monitor) available() bool {
	return !m.paused && (m.cfg.Gateway == "" || m.gate.ready)
}

func (m *Monitor) fullScan() {
	for _, t := range m.queue {
		t.due = time.Time{}
	}
	heap.Init(&m.queue)
}

// 仅记录实际运行区间，定期写入截止时间，避免异常退出后把停机时间算作覆盖。
func (m *Monitor) trackCoverage(now time.Time) {
	if m.coverageID != 0 {
		if _, err := m.db.Exec("UPDATE coverage SET stop=? WHERE id=?", now.UnixMilli(), m.coverageID); err != nil {
			slog.Error(err.Error())
		}
		if !m.available() {
			m.coverageID = 0
		}
	} else if m.available() {
		res, err := m.db.Exec("INSERT INTO coverage(start,stop) VALUES(?,?)", now.UnixMilli(), now.UnixMilli())
		if err != nil {
			slog.Error(err.Error())
			return
		}
		m.coverageID, _ = res.LastInsertId()
	}
}

func (m *Monitor) checkpoint() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trackCoverage(time.Now())
}

// 保留原始断网起点，仅从持续时间及提醒计时中扣除不可观测时段。
func (m *Monitor) adjusted(s State, now time.Time) State {
	if !s.Since.IsZero() && !m.gate.since.IsZero() {
		start := m.gate.since
		if s.Since.After(start) {
			start = s.Since
		}
		s.Excluded += max(0, now.Sub(start))
	}
	return s
}
func (m *Monitor) closeGap(tx *sql.Tx, now time.Time) error {
	if _, err := tx.Exec("UPDATE gateway_gaps SET stop=? WHERE stop IS NULL", now.UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM outbox WHERE kind=? AND channel<>'local'", gatewayDown); err != nil {
		return err
	}
	for _, t := range m.nodes {
		if s := m.adjusted(t.State, now); s != t.State {
			if _, err := tx.Exec("UPDATE nodes SET state=? WHERE ip=?", encode(s), t.IP); err != nil {
				return err
			}
		}
	}
	return nil
}
func (m *Monitor) applyGap(now time.Time) {
	if m.gate.since.IsZero() {
		return
	}
	for _, t := range m.nodes {
		t.State = m.adjusted(t.State, now)
	}
}

func (m *Monitor) gatewayEvent(now time.Time, kind string) error {
	ev := Event{IP: m.cfg.Gateway, Name: "接入网关", At: now, Kind: kind, Start: m.gate.since}
	if kind == gatewayDown {
		ev.Start = m.gate.firstFailure
		count := 0
		for _, t := range m.nodes {
			if t.Enabled {
				count++
			}
		}
		ev.Detail = fmt.Sprintf("%s · %s 中断，停止探测 %d 个节点，每 %d 分钟重试", ev.IP, ev.Start.Format(stamp), count, m.cfg.GatewayRetry)
	} else {
		ev.Duration = now.Sub(ev.Start)
		ev.Detail = fmt.Sprintf("%s · %s 至 %s，中断 %s，开始全量探测", ev.IP, ev.Start.Format(stamp), now.Format(stamp), ev.Duration.Round(time.Second))
	}
	err := transaction(m.db, func(tx *sql.Tx) error {
		if kind == gatewayDown {
			if _, err := tx.Exec("INSERT INTO gateway_gaps(start) VALUES(?)", ev.Start.UnixMilli()); err != nil {
				return err
			}
		} else {
			if err := m.closeGap(tx, now); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE outbox SET due=? WHERE kind=? AND attempt>0", now.UnixMilli(), report); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO events(ip,kind,at,data) VALUES(?,?,?,?)", ev.IP, ev.Kind, now.Unix(), encode(ev)); err != nil {
			return err
		}
		return enqueue(tx, m.cfg, ev)
	})
	if err != nil {
		return err
	}
	if kind == gatewayDown {
		m.gate.since = ev.Start
	} else {
		m.applyGap(now)
		m.gate.since = time.Time{}
		m.fullScan()
	}
	logEvent(kind, ev.IP, ev.Detail)
	wake(m.notify)
	return nil
}

func (m *Monitor) gatewayResult(r Result, now time.Time) {
	g := &m.gate
	slog.Debug("网关探测", "ip", m.cfg.Gateway, "rtt", r.RTT, "reason", r.Reason, "error", r.Err)
	wasReady := g.ready
	defer func() {
		if wasReady != g.ready {
			m.trackCoverage(now)
		}
		m.dirty = true
	}()
	g.next = now.Add(time.Second)
	if r.Err != nil {
		if g.fault != r.Err.Error() {
			slog.Error("网关探测错误", "error", r.Err)
		}
		g.fault = r.Err.Error()
		g.ready = false
		g.failures, g.successes = 0, 0
		if wasReady {
			m.epoch++
		}
		g.next = now.Add(time.Duration(m.cfg.GatewayRetry) * time.Minute)
		return
	}
	g.fault = ""
	if r.Reason != "" {
		g.successes = 0
		if g.since.IsZero() {
			if g.failures == 0 {
				slog.Warn("网关开始重试", "ip", m.cfg.Gateway, "reason", r.Reason)
				g.firstFailure = now
				m.epoch++
			}
			g.ready = false
			g.failures++
			if g.failures < 3 {
				return
			}
			if err := m.gatewayEvent(now, gatewayDown); err != nil {
				slog.Error(err.Error())
				return
			}
		}
		g.next = now.Add(time.Duration(m.cfg.GatewayRetry) * time.Minute)
		return
	}
	g.failures = 0
	if !g.since.IsZero() {
		g.successes++
		if g.successes < 2 {
			return
		}
		if err := m.gatewayEvent(now, gatewayUp); err != nil {
			slog.Error(err.Error())
			return
		}
	}
	g.successes = 0
	g.ready = true
	g.verified = now
	g.next = now.Add(min(10*time.Second, time.Duration(m.policies[0].Normal)*time.Millisecond))
}
