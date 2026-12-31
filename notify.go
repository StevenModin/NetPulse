package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const report = "REPORT"

var labels = map[string]string{gatewayDown: "网关中断", gatewayUp: "网关恢复", up: "正常", retry: "重试中", down: "确认断网", checking: "恢复复检", jitter: "延迟抖动", outage: "断网告警", recovery: "正式恢复", reminder: "持续断网", "RECHECK_FAILED": "复检失败", report: "监控报表"}

const stamp = "2006-01-02 15:04:05"

func enqueue(tx *sql.Tx, c Config, ev Event) error {
	for key := range c.channels() {
		if _, e := tx.Exec("INSERT INTO outbox(channel,kind,due,attempt,data) VALUES(?,?,?,0,?)", key, ev.Kind, ev.At.UnixMilli(), encode(ev)); e != nil {
			return e
		}
	}
	return nil
}

type batch struct {
	Channel, Kind string
	IDs           []int64
	Events        []Event
	Attempt       int
}

func pending(db *sql.DB, c Config, now time.Time) ([]batch, error) {
	rows, e := db.Query("SELECT id,channel,kind,due,attempt,data FROM outbox WHERE due<=? ORDER BY (channel='local') DESC,due,id", now.UnixMilli())
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var list []batch
	groups := map[string]int{}
	for rows.Next() {
		var id, due int64
		var channel, kind, raw string
		var attempt int
		if e = rows.Scan(&id, &channel, &kind, &due, &attempt, &raw); e != nil {
			return nil, e
		}
		key := fmt.Sprint(channel, "/", kind, "/", attempt)
		single := kind == report || kind == gatewayDown || kind == gatewayUp
		if single {
			key = fmt.Sprint(id)
		}
		i, ok := groups[key]
		if !ok {
			if !single && attempt == 0 && due+int64(c.Window)*1000 > now.UnixMilli() {
				continue
			}
			i = len(list)
			groups[key] = i
			list = append(list, batch{Channel: channel, Kind: kind, Attempt: attempt})
		}
		var ev Event
		if e = json.Unmarshal([]byte(raw), &ev); e != nil {
			return nil, e
		}
		list[i].IDs = append(list[i].IDs, id)
		list[i].Events = append(list[i].Events, ev)
	}
	return list, rows.Err()
}
func (b batch) message() (string, string) {
	title := labels[b.Kind]
	if b.Kind == report {
		ev := b.Events[0]
		if b.Attempt > 0 {
			title += " · 延迟补发"
			ev.Detail += "\n此前投递失败，现补发原定时刻的快照"
		}
		if ev.ReportStatus != "" {
			title += " · " + ev.ReportStatus
		}
		return title, ev.Detail
	}
	if b.Kind == gatewayDown || b.Kind == gatewayUp {
		return title, b.Events[0].Detail
	}
	title += fmt.Sprintf(" · %d 个节点", len(b.Events))
	var body strings.Builder
	for i, v := range b.Events {
		if body.Len() > 1750 {
			fmt.Fprintf(&body, "另有 %d 个节点，详情见异常日志", len(b.Events)-i)
			break
		}
		fmt.Fprintf(&body, "%s (%s) · %s\n%s → %s · %s\n", v.Name, v.IP, v.Detail, v.Start.Local().Format(stamp), v.At.Local().Format(stamp), v.Duration.Round(time.Second))
		if b.Kind == outage && v.Port != "" {
			fmt.Fprintf(&body, "【紧急处置】\nsystem-view\ninterface %s\nip address %s 30 sub\n", v.Port, v.IP)
		}
	}
	return title, body.String()
}

func settle(db *sql.DB, b batch, failed bool) error {
	return transaction(db, func(tx *sql.Tx) error {
		for _, id := range b.IDs {
			var e error
			durable := b.Channel != "local" && (b.Kind == report || b.Kind == gatewayDown || b.Kind == gatewayUp)
			if failed && (b.Attempt < 2 || durable) {
				_, e = tx.Exec("UPDATE outbox SET due=?,attempt=attempt+1 WHERE id=? AND kind=?", time.Now().Add(time.Duration(15<<min(4, b.Attempt))*time.Second).UnixMilli(), id, b.Kind)
			} else {
				_, e = tx.Exec("DELETE FROM outbox WHERE id=? AND kind=?", id, b.Kind)
			}
			if e != nil {
				return e
			}
		}
		return nil
	})
}
func (m *Monitor) dispatch(ctx context.Context, local func(string, string) error) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-m.notify:
		}
		c := m.config()
		batches, e := pending(m.db, c, time.Now())
		if e != nil {
			slog.Error(e.Error())
			timer.Reset(5 * time.Second)
			continue
		}
		if len(batches) == 0 {
			var due sql.NullInt64
			e = m.db.QueryRow("SELECT min(due+CASE WHEN attempt=0 AND kind NOT IN ('GATEWAY_DOWN','GATEWAY_UP','REPORT') THEN ? ELSE 0 END) FROM outbox", c.Window*1000).Scan(&due)
			if e != nil {
				slog.Error(e.Error())
				timer.Reset(5 * time.Second)
			} else if due.Valid {
				timer.Reset(time.Until(time.UnixMilli(due.Int64)))
			}
			continue
		}
		channels := c.deliveryChannels()
		delay := time.Duration(0)
		for _, b := range batches {
			if ctx.Err() != nil {
				return
			}
			title, body := b.message()
			e = nil
			if b.Channel == "local" {
				e = local(title, body)
			} else if d, ok := channels[b.Channel]; ok {
				if b.Kind == gatewayDown {
					var exists bool
					if err := m.db.QueryRow("SELECT EXISTS(SELECT 1 FROM outbox WHERE id=? AND kind=?)", b.IDs[0], gatewayDown).Scan(&exists); err != nil {
						slog.Error(err.Error())
						delay = time.Second
						continue
					}
					if !exists {
						continue
					}
				}
				e = post(ctx, d, title, body, b.Kind == outage)
			}
			if ctx.Err() != nil {
				return
			}
			if e != nil {
				slog.Warn("通知发送失败", "title", title, "attempt", b.Attempt+1, "error", e)
			}
			if err := settle(m.db, b, e != nil); err != nil {
				slog.Error(err.Error())
				delay = 5 * time.Second
			}
		}
		timer.Reset(delay)
	}
}
func (s *Snapshot) reportNodes(available bool) (string, string) {
	a := s.Counts
	abnormal := a[1] + a[2] + a[3]
	unknown := s.Enabled - a[0] - abnormal
	status := "全部正常"
	body := fmt.Sprintf("节点状态  %d / %d 正常", a[0], s.Enabled)
	switch {
	case !available:
		status = s.Status
		body = fmt.Sprintf("节点状态  未知（最后正常 %d / %d）", a[0], s.Enabled)
	case s.Enabled == 0:
		return "无启用节点", "节点状态  无启用节点"
	case abnormal > 0:
		status = fmt.Sprintf("%d 个节点异常", abnormal)
	case unknown > 0:
		status = fmt.Sprintf("%d 个节点状态未知", unknown)
	}
	var parts []string
	add := func(name string, n int) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", name, n))
		}
	}
	add("断网", a[2])
	add("重试", a[1])
	add("复检", a[3])
	if len(parts) > 0 {
		body += "\n异常分布  " + strings.Join(parts, " · ")
	}
	if unknown > 0 {
		body += fmt.Sprintf("\n未知节点  %d 个", unknown)
	}
	return status, body
}

func (m *Monitor) reportAt(now time.Time, c Config) error {
	for _, v := range parts(c.Reports) {
		if v != now.Format("15:04") {
			continue
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.trackCoverage(now)
		snap := m.captureLocked(true, false)
		defer wake(m.notify)
		return transaction(m.db, func(tx *sql.Tx) error {
			slot := now.Format("2006-01-02 15:04")
			res, e := tx.Exec("INSERT OR IGNORE INTO reports VALUES(?,?)", slot, now.Unix())
			if e != nil {
				return e
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}
			var start int64
			if e = tx.QueryRow("SELECT coalesce(max(at),?) FROM reports WHERE at<?", now.Add(-24*time.Hour).Unix(), now.Unix()).Scan(&start); e != nil {
				return e
			}
			var count, affected int
			if e = tx.QueryRow("SELECT count(*),count(distinct ip) FROM events WHERE at>=? AND at<? AND kind='OUTAGE'", start, now.Unix()).Scan(&count, &affected); e != nil {
				return e
			}
			begin := time.Unix(start, 0).In(now.Location())
			layout := "01-02 15:04"
			if begin.Year() != now.Year() {
				layout = "2006-01-02 15:04"
			}
			status, nodes := snap.reportNodes(m.available())
			detail := fmt.Sprintf("%s → %s\n\n%s\n断网事件  %d 次", begin.Format(layout), now.Format(layout), nodes, count)
			if count > 0 {
				detail += fmt.Sprintf(" · 涉及 %d 个节点", affected)
			}
			from, to := start*1000, now.UnixMilli()
			var covered, gaps, lost int64
			if e = tx.QueryRow("SELECT coalesce(sum(min(stop,?)-max(start,?)),0) FROM coverage WHERE start<? AND stop>?", to, from, to, from).Scan(&covered); e != nil {
				return e
			}
			if e = tx.QueryRow("SELECT count(*),coalesce(sum(min(coalesce(stop,?),?)-max(start,?)),0) FROM gateway_gaps WHERE start<? AND (stop IS NULL OR stop>?)", to, to, from, to, from).Scan(&gaps, &lost); e != nil {
				return e
			}
			if gaps > 0 {
				detail += fmt.Sprintf("\n网关中断  %d 次 · 累计 %s", gaps, (time.Duration(lost) * time.Millisecond).Round(time.Second))
				if !m.gate.since.IsZero() && !snap.Paused {
					detail += fmt.Sprintf("\n网关状态  %s 自 %s 中断，已持续 %s", m.cfg.Gateway, m.gate.since.Format(layout), now.Sub(m.gate.since).Round(time.Second))
				} else if m.cfg.Gateway != "" && m.available() {
					detail += "，当前正常"
				}
			}
			detail += fmt.Sprintf("\n监控覆盖  %.2f%%", 100*float64(covered)/float64(to-from))
			return enqueue(tx, c, Event{At: now, Kind: report, ReportStatus: status, Detail: detail})
		})
	}
	return nil
}
