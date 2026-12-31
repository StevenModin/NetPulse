package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestGatewaySettings(t *testing.T) {
	m := testMonitor(t)
	for _, old := range []string{"192.0.2.1", "192.0.2.1,192.0.2.2"} {
		_, err := m.db.Exec("INSERT OR REPLACE INTO settings VALUES(1,?)", encode(map[string]string{"Gateways": old}))
		must(t, err)
		must(t, m.load())
		if m.cfg.GatewayRetry != 1 {
			t.Fatal(m.cfg)
		}
		if !strings.Contains(old, ",") {
			if m.cfg.Gateway != old {
				t.Fatal(m.cfg)
			}
			continue
		}
		m.toggleMonitoring()
		if !m.paused || m.snapshot(true).Banner == "" {
			t.Fatal("旧多网关未提示")
		}
	}
	c := defaults()
	for _, bad := range []string{"0.0.0.0", "::", "::1,::2", "fe80::1%1"} {
		c.Gateway = bad
		if m.configure(c) == nil {
			t.Fatal(bad)
		}
	}
	must(t, m.configure(defaults()))
	m.toggleMonitoring()
	if !m.available() {
		t.Fatal("清空后应直接监控")
	}
}

func TestGatewayCycle(t *testing.T) {
	m := testMonitor(t)
	c := defaults()
	c.Gateway = "192.0.2.1"
	c.Webhooks = []endpoint{{URL: "https://example.test", Enabled: true}}
	c.Reports = "10:00,11:00"
	must(t, m.configure(c))
	must(t, m.change("", []Node{{IP: "192.0.2.2", Enabled: true}, {IP: "192.0.2.3", Enabled: true}}))
	x := m.nodes["192.0.2.2"]
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.Local)
	state := State{Status: down, Since: start.Add(20 * time.Minute)}
	must(t, m.save(x, state, Event{}))
	x.State = state
	_, err := m.db.Exec("INSERT INTO reports VALUES('previous',?)", start.Unix())
	must(t, err)
	m.toggleMonitoring()
	m.gatewayResult(Result{}, start)
	loss := Result{Reason: "timeout"}
	gap := start.Add(30 * time.Minute)
	for i := range 3 {
		m.gatewayResult(loss, gap.Add(time.Duration(i)*time.Second))
		if m.available() || (i < 2 && !m.gate.since.IsZero()) {
			t.Fatal(m.gate)
		}
	}
	m.gatewayResult(loss, gap.Add(time.Minute))
	if m.snapshot(true).Status != "网关中断" || m.paused || m.gate.next != gap.Add(2*time.Minute) {
		t.Fatal(m.gate)
	}
	must(t, m.reportAt(start.Add(time.Hour), c))
	// 重启后仍需复核未结束的中断。
	m = &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, m.load())
	m.toggleMonitoring()
	end := start.Add(75 * time.Minute)
	m.gatewayResult(Result{}, end.Add(-time.Second))
	if m.available() {
		t.Fatal("恢复需要二次确认")
	}
	m.gatewayResult(Result{}, end)
	if !m.available() || len(m.queue) != 2 {
		t.Fatal(m.gate)
	}
	for _, v := range m.queue {
		if !v.due.IsZero() {
			t.Fatal(v)
		}
	}
	x = m.nodes[x.IP]
	if x.Excluded != 45*time.Minute {
		t.Fatal(x.State)
	}
	s, ev := x.next(preset(1), loss, end)
	if ev.Kind != "" || s.Step != 0 {
		t.Fatal("提醒未扣除中断", ev)
	}
	s, _ = s.next(preset(1), Result{}, end)
	_, ev = s.next(preset(1), Result{}, end.Add(time.Second))
	if ev.Duration != 10*time.Minute+time.Second || ev.Kind != recovery {
		t.Fatal(ev)
	}
	must(t, m.reportAt(start.Add(2*time.Hour), c))
	logs, err := history(m.db, "", "", 0, end.Unix()+1, 1)
	must(t, err)
	if logs.Total != 2 || logs.Rows[0].Kind != gatewayUp || logs.Rows[1].Kind != gatewayDown {
		t.Fatal(logs)
	}
	list, err := pending(m.db, c, start.Add(2*time.Hour))
	must(t, err)
	var reports []string
	var recovered bool
	for _, b := range list {
		if b.Channel == "local" {
			continue
		}
		_, msg := b.message()
		switch b.Kind {
		case gatewayDown:
			t.Fatal("残留过期中断消息")
		case gatewayUp:
			recovered = strings.Contains(msg, "45m0s")
		case report:
			reports = append(reports, msg)
		}
	}
	if !recovered || len(reports) != 2 || !strings.Contains(reports[0], "节点状态  未知（最后正常 ") || !strings.Contains(reports[0], "50.00%") || !strings.Contains(reports[1], "75.00%") || !strings.Contains(reports[1], "网关中断  1 次 · 累计 15m0s") {
		t.Fatal(list)
	}
}

func TestSchedulerGatewayFailure(t *testing.T) {
	m := testMonitor(t)
	c := defaults()
	c.Gateway = "192.0.2.1"
	must(t, m.configure(c))
	must(t, m.change("", []Node{{IP: "192.0.2.2", Enabled: true}}))
	m.fullScan()
	calls := make(chan string, 16)
	first := true
	m.probeFn = func(ip string, _ int) Result {
		calls <- ip
		if ip == c.Gateway && first {
			first = false
			return Result{}
		}
		return Result{Reason: "timeout"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	m.toggleMonitoring()
	go func() { m.run(ctx); close(done) }()
	for _, want := range []string{c.Gateway, "192.0.2.2", c.Gateway, c.Gateway, c.Gateway} {
		select {
		case got := <-calls:
			if got != want {
				t.Fatal(got, want)
			}
		case <-ctx.Done():
			t.Fatal("未完成网关确认")
		}
	}
	for m.snapshot(true).Status != "网关中断" && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	snap := m.snapshot(true)
	if snap.Status != "网关中断" || !snap.Rows[0].Last.IsZero() || snap.Rows[0].Status != up {
		t.Fatal(snap)
	}
	m.toggleMonitoring()
	if !m.snapshot(true).Paused {
		t.Fatal("无法暂停")
	}
}

func TestDirectFailures(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{IP: "192.0.2.2", Enabled: true}, {IP: "192.0.2.3", Enabled: true}}))
	m.fullScan()
	m.probeFn = func(ip string, _ int) Result {
		if ip != "192.0.2.2" && ip != "192.0.2.3" {
			t.Errorf("额外探测 %s", ip)
		}
		return Result{Reason: "timeout"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	done := make(chan struct{})
	m.toggleMonitoring()
	go func() { m.run(ctx); close(done) }()
	for m.snapshot(true).Counts[1] != 2 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if snap := m.snapshot(true); snap.Counts[1] != 2 || snap.Status != "运行中" {
		t.Fatal(snap)
	}
}

func TestReportDeliveryBacklog(t *testing.T) {
	m := testMonitor(t)
	c := defaults()
	c.Webhooks = []endpoint{{URL: "https://example.test", Enabled: true}}
	c.Reports = "10:00,11:00"
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.Local)
	must(t, m.reportAt(now, c))
	must(t, m.reportAt(now.Add(time.Hour), c))
	for attempt := range 5 {
		list, err := pending(m.db, c, time.Now().Add(48*time.Hour))
		must(t, err)
		count := 0
		for _, b := range list {
			if b.Channel == "local" {
				continue
			}
			title, _ := b.message()
			if b.Attempt != attempt || len(b.Events) != 1 || (attempt > 0 && !strings.Contains(title, "补发")) {
				t.Fatal(b)
			}
			must(t, settle(m.db, b, true))
			count++
		}
		if count != 2 {
			t.Fatal("报表被合并或丢弃", count)
		}
	}
}
