package main

import (
	"container/heap"
	"context"
	"database/sql"
	"fmt"
	"hash/crc32"
	"log/slog"
	"sync"
	"time"
)

type Row struct {
	Node
	State
	Last       time.Time
	RTT        time.Duration
	Error      string
	Jitters    int
	PolicyName string
}
type target struct {
	Row
	due   time.Time
	index int
}
type schedule []*target

func (h schedule) Len() int           { return len(h) }
func (h schedule) Less(i, j int) bool { return h[i].due.Before(h[j].due) }
func (h schedule) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *schedule) Push(x any)        { t := x.(*target); t.index = len(*h); *h = append(*h, t) }
func (h *schedule) Pop() any {
	i := len(*h) - 1
	t := (*h)[i]
	(*h)[i] = nil
	*h = (*h)[:i]
	t.index = -1
	return t
}

type Monitor struct {
	mu             sync.Mutex
	db             *sql.DB
	cfg            Config
	level          slog.LevelVar
	policies       map[int64]SavedPolicy
	nodes          map[string]*target
	queue          schedule
	paused, dirty  bool
	gate           gatewayState
	epoch          uint64
	coverageID     int64
	legacyGateways string
	wake           chan struct{}
	notify         chan struct{}
	probeFn        func(string, int) Result
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *Monitor) config() Config { m.mu.Lock(); defer m.mu.Unlock(); return m.cfg }
func (m *Monitor) toggleMonitoring() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.legacyGateways != "" {
		return
	}
	m.paused = !m.paused
	if m.cfg.Gateway != "" {
		m.epoch++
		m.gate = gatewayState{since: m.gate.since}
	}
	m.trackCoverage(time.Now())
	m.dirty = true
	wake(m.wake)
}

func (m *Monitor) add(n Node, s State) {
	t := &target{Row: Row{Node: n, State: s}, index: -1}
	m.nodes[n.IP] = t
	if n.Enabled {
		spread := min(5000, m.policy(n).Normal)
		if s.Status != up {
			spread = 500
		}
		t.due = time.Now().Add(time.Duration(crc32.ChecksumIEEE([]byte(n.IP))%uint32(spread)) * time.Millisecond)
		heap.Push(&m.queue, t)
	}
}
func (m *Monitor) remove(ip string) {
	if t := m.nodes[ip]; t != nil && t.index >= 0 {
		heap.Remove(&m.queue, t.index)
	}
	delete(m.nodes, ip)
}
func (m *Monitor) reschedule(t *target) {
	if t.index < 0 || t.Last.IsZero() {
		return
	}
	t.due = t.Last.Add(t.interval(m.policy(t.Node)))
	heap.Fix(&m.queue, t.index)
}
func (m *Monitor) complete(t *target, r Result, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commitResult(t, r, now)
}
func (m *Monitor) commitResult(t *target, r Result, now time.Time) {
	if m.nodes[t.IP] != t {
		return
	}
	p := m.policy(t.Node)
	s, ev := t.next(p, r, now)
	if m.level.Level() == slog.LevelDebug {
		slog.Debug("节点探测", "ip", t.IP, "rtt", r.RTT, "reason", r.Reason, "error", r.Err)
	}
	previousError := t.Error
	t.Last, t.RTT, t.Error = now, r.RTT, r.Reason
	if r.Err != nil {
		t.Error = "探测错误 · " + r.Err.Error()
		if previousError != t.Error {
			slog.Error("节点探测错误", "ip", t.IP, "error", r.Err)
		}
	} else if s != t.State || ev.Kind != "" {
		if err := m.save(t, s, ev); err != nil {
			slog.Error(err.Error())
			t.Error = "数据库写入失败"
		} else {
			t.State = s
			if ev.Kind != "" {
				logEvent(ev.Kind, t.IP, ev.Detail)
			}
			switch ev.Kind {
			case outage, recovery, reminder:
				wake(m.notify)
			}
			if ev.Kind == jitter {
				t.Jitters++
			}
		}
	}
	t.due = now.Add(t.interval(p))
	heap.Push(&m.queue, t)
	m.dirty = true
}

type job struct {
	t       *target
	timeout int
	epoch   uint64
}

type completion struct {
	job
	result Result
	at     time.Time
}

func (m *Monitor) run(ctx context.Context) {
	tick := time.NewTimer(0)
	defer tick.Stop()
	jobs := make(chan job, maxWorkers)
	done := make(chan completion, maxWorkers)
	var workers sync.WaitGroup
	defer func() { close(jobs); workers.Wait() }()
	active, capacity := 0, 0
	var results []completion
	for {
		select {
		case <-ctx.Done():
			return
		case x := <-done:
			results = append(results, x)
		case <-tick.C:
		case <-m.wake:
		}
		for len(done) > 0 {
			results = append(results, <-done)
		}
		m.mu.Lock()
		now := time.Now()
		// 同批失败共用一次复核。网关检查期间不派发新任务，也不持锁等待 ICMP。
		if !m.paused && m.cfg.Gateway != "" {
			check := !now.Before(m.gate.next)
			for _, x := range results {
				// 同一时钟刻度内完成的失败也要复核，不能沿用派发前的网关结果。
				if x.epoch == m.epoch && x.result.Reason != "" && !x.at.Before(m.gate.verified) {
					check = true
				}
			}
			if check {
				ip, timeout, epoch := m.cfg.Gateway, m.policies[0].Timeout, m.epoch
				m.mu.Unlock()
				r := m.probeFn(ip, timeout)
				m.mu.Lock()
				if epoch == m.epoch {
					m.gatewayResult(r, time.Now())
				}
			}
		}
		for _, x := range results {
			active--
			if m.nodes[x.t.IP] != x.t {
				continue
			}
			if x.epoch != m.epoch {
				x.t.due = time.Time{}
				heap.Push(&m.queue, x.t)
			} else {
				m.commitResult(x.t, x.result, x.at)
			}
		}
		results = results[:0]
		limit := m.cfg.workerLimit()
		for m.available() && active < limit && len(m.queue) > 0 && !m.queue[0].due.After(time.Now()) {
			if active == capacity {
				capacity++
				workers.Go(func() {
					for j := range jobs {
						r := m.probeFn(j.t.IP, j.timeout)
						done <- completion{j, r, time.Now()}
					}
				})
			}
			t := heap.Pop(&m.queue).(*target)
			jobs <- job{t, m.policy(t.Node).Timeout, m.epoch}
			active++
		}
		if !m.paused {
			next := m.gate.next
			if m.available() && active < limit && len(m.queue) > 0 && (m.cfg.Gateway == "" || m.queue[0].due.Before(next)) {
				tick.Reset(time.Until(m.queue[0].due))
			} else if m.cfg.Gateway != "" {
				tick.Reset(time.Until(next))
			}
		}
		m.mu.Unlock()
	}
}

type Snapshot struct {
	Rows                          []Row
	Counts                        [4]int
	Paused                        bool
	Status, Banner, GatewayStatus string
	Enabled                       int
	Policies                      []SavedPolicy
}

// 统计卡和明细筛选共用同一口径。未完成有效探测的 UP 节点不计入在线。
func (r *Row) statusIndex() int {
	if r.Enabled {
		switch r.Status {
		case up:
			if !r.Last.IsZero() && r.Error == "" {
				return 0
			}
		case retry:
			return 1
		case down:
			return 2
		case checking:
			return 3
		}
	}
	return -1
}

func (m *Monitor) snapshot(force bool) *Snapshot {
	return m.capture(force, true)
}
func (m *Monitor) capture(force, rows bool) *Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.captureLocked(force, rows)
}
func (m *Monitor) captureLocked(force, rows bool) *Snapshot {
	if !force && !m.dirty && (m.paused || m.gate.since.IsZero()) {
		return nil
	}
	snap := &Snapshot{Paused: m.paused, Status: "运行中"}
	switch {
	case m.legacyGateways != "":
		snap.Status = "已暂停"
		snap.Banner = "旧网关配置不适用，请在系统设置中指定一个网关或清空后保存"
	case m.paused:
		snap.Status = "已暂停"
	case !m.gate.since.IsZero():
		snap.Status = "网关中断"
		snap.Banner = fmt.Sprintf("网关中断 · %s · 已持续 %s · %s 后重测 · 设备状态为最后已知值", m.cfg.Gateway, time.Since(m.gate.since).Round(time.Second), max(0, time.Until(m.gate.next).Round(time.Second)))
	case !m.available():
		snap.Status = "网关检测中"
		snap.Banner = "正在检测接入网关 " + m.cfg.Gateway + "，等待设备探测"
	}
	if !m.paused && m.gate.fault != "" {
		snap.Banner = "网关探测错误，等待重试 · " + m.gate.fault
	}
	if m.cfg.Gateway != "" {
		switch {
		case m.paused:
			snap.GatewayStatus = "未检测"
		case m.gate.fault != "":
			snap.GatewayStatus = "检测错误"
		case !m.gate.since.IsZero():
			snap.GatewayStatus = "中断"
		case m.gate.ready:
			snap.GatewayStatus = "正常"
		default:
			snap.GatewayStatus = "检测中"
		}
	}
	if rows {
		snap.Rows = make([]Row, 0, len(m.nodes))
		snap.Policies = m.policyList()
	}
	for _, t := range m.nodes {
		if rows {
			r := t.Row
			r.PolicyName = m.policies[r.PolicyID].Name
			snap.Rows = append(snap.Rows, r)
		}
		if t.Enabled {
			snap.Enabled++
		}
		if i := t.statusIndex(); i >= 0 {
			snap.Counts[i]++
		}
	}
	if !force {
		m.dirty = false
	}
	return snap
}
