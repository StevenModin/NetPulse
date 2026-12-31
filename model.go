package main

import (
	"fmt"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	up       = "UP"
	retry    = "RETRYING"
	down     = "DOWN"
	checking = "RECOVERING"
	jitter   = "JITTER"
	outage   = "OUTAGE"
	recovery = "RECOVERY"
	reminder = "REMINDER"
)

type Policy struct {
	Normal, Retry, Track, Check, Timeout, Failures, Successes, Slow int
	Steps                                                           string
}

const defaultPolicyName = "全局默认策略"

type SavedPolicy struct {
	ID   int64
	Name string
	Policy
	Nodes int `json:"-"`
}
type Config struct {
	Workers, Window, JitterDays, EventDays, LogDays int
	PerCPU                                          bool
	Webhooks                                        []endpoint
	GatewayRetry                                    int
	Gateway, Reports, LogLevel                      string
}

func preset(i int) Policy {
	return []Policy{
		{60000, 5000, 30000, 5000, 2000, 4, 3, 300, "15m,1h,4h"},
		{30000, 3000, 15000, 3000, 1500, 3, 2, 200, "15m,1h,4h"},
		{5000, 2000, 5000, 2000, 1000, 3, 2, 100, "15m,1h,4h"},
	}[i]
}
func defaults() Config {
	return Config{GatewayRetry: 1, Workers: 4, PerCPU: true, Window: 10, JitterDays: 90, EventDays: 365, LogDays: 7, LogLevel: "warning"}
}

const maxWorkers = 256

func (c Config) workerLimit() int {
	if c.PerCPU {
		return min(maxWorkers, c.Workers*runtime.NumCPU())
	}
	return c.Workers
}

func (c Config) workerText() string {
	v := strconv.Itoa(c.Workers)
	if c.PerCPU {
		v += "*cpu"
	}
	return v
}

func (c *Config) setWorkers(input string) error {
	value, perCPU := strings.CutSuffix(strings.ToLower(strings.TrimSpace(input)), "*cpu")
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < 1 || n > maxWorkers {
		return fmt.Errorf("最大并发请填写 1–256 的整数或 CPU 倍数，例如 4*cpu")
	}
	c.Workers, c.PerCPU = n, perCPU
	return nil
}
func parts(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(",， \n\t", r) })
}
func (p Policy) valid() error {
	if p.Timeout < 50 || p.Timeout > 60000 || p.Slow < 1 || p.Slow >= p.Timeout {
		return fmt.Errorf("超时须为 50–60000 ms，延迟阈值须为正且小于超时")
	}
	for _, v := range []int{p.Normal, p.Retry, p.Track, p.Check} {
		if v <= p.Timeout || v > 86400000 {
			return fmt.Errorf("各探测间隔须大于超时且不超过 24 小时")
		}
	}
	if p.Failures < 2 || p.Successes < 2 || p.Failures > 100 || p.Successes > 100 {
		return fmt.Errorf("连续失败和恢复次数须在 2–100 之间")
	}
	var last time.Duration
	for _, s := range parts(p.Steps) {
		d, e := time.ParseDuration(s)
		if e != nil || d <= last {
			return fmt.Errorf("提醒阶梯须为递增的正时长，例如 15m,1h,4h")
		}
		last = d
	}
	return nil
}
func (c Config) valid() error {
	if _, ok := logLevels[c.LogLevel]; !ok {
		return fmt.Errorf("运行日志等级无效")
	}
	if c.Workers < 1 || c.Workers > 256 || c.Window < 0 || c.Window > 120 {
		return fmt.Errorf("并发 1–256，聚合窗口 0–120 秒")
	}
	for _, d := range []int{c.JitterDays, c.EventDays, c.LogDays} {
		if d < 1 || d > 3650 {
			return fmt.Errorf("保留天数须为 1–3650")
		}
	}
	if c.Gateway != "" {
		if err := validateGateway(c.Gateway); err != nil {
			return err
		}
	}
	if c.GatewayRetry < 1 || c.GatewayRetry > 1440 {
		return fmt.Errorf("网关中断重试间隔应为 1–1440 分钟")
	}
	seen := map[string]bool{}
	for i, hook := range c.Webhooks {
		s := hook.URL
		if !hook.validURL() || seen[s] {
			return fmt.Errorf("第 %d 个 Webhook 地址无效或重复", i+1)
		}
		seen[s] = true
	}
	for _, s := range parts(c.Reports) {
		if _, e := time.Parse("15:04", s); e != nil {
			return fmt.Errorf("报表时间使用 HH:MM")
		}
	}
	return nil
}

type Node struct {
	IP, Name, Port string
	Enabled        bool
	PolicyID       int64
}

func (p *Policy) fields() []*int {
	return []*int{&p.Normal, &p.Retry, &p.Track, &p.Check, &p.Timeout, &p.Failures, &p.Successes, &p.Slow}
}
func (n *Node) normalize() error {
	a, e := netip.ParseAddr(strings.TrimSpace(n.IP))
	if e != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
		return fmt.Errorf("无效节点 IP %q", n.IP)
	}
	n.IP = a.Unmap().String()
	n.Name = strings.TrimSpace(n.Name)
	if n.Name == "" {
		n.Name = n.IP
	}
	if strings.ContainsAny(n.Name+n.Port, "\r\n") {
		return fmt.Errorf("名称和接口不能包含换行")
	}
	return nil
}

type State struct {
	Excluded         time.Duration
	Status           string
	Fail, OK, Step   int
	Since, LastAlert time.Time
}
type Result struct {
	RTT    time.Duration
	Reason string
	Err    error
}
type Event struct {
	IP, Name, Port, Kind, Detail string
	ReportStatus                 string `json:",omitempty"`
	At, Start                    time.Time
	Duration                     time.Duration
}

func (s State) interval(p Policy) time.Duration {
	d := p.Normal
	switch s.Status {
	case retry:
		d = p.Retry
	case down:
		d = p.Track
	case checking:
		d = p.Check
	}
	return time.Duration(d) * time.Millisecond
}
func (s State) offline() bool { return s.Status == down || s.Status == checking }

// 探测器自身出错不构成节点丢包。复检失败不能开启新的中断周期。
func (s State) next(p Policy, r Result, now time.Time) (State, Event) {
	excluded := s.Excluded
	ev := Event{At: now, Start: s.Since, Detail: r.Reason}
	if r.Err != nil {
		return s, ev
	}
	if s.Status == up && r.Reason == "" && r.RTT <= time.Duration(p.Slow)*time.Millisecond {
		return s, ev
	}
	if r.Reason != "" {
		switch s.Status {
		case up:
			s.Status = retry
			s.Since = now
			s.Fail = 1
			ev.Kind = retry
		case retry:
			s.Fail++
			if s.Fail >= p.Failures {
				s.Status = down
				s.LastAlert = now
				ev.Kind = outage
				ev.Detail = fmt.Sprintf("连续失败 %d 次 · %s", s.Fail, r.Reason)
			}
		case checking:
			s.Status = down
			s.OK = 0
			ev.Kind = "RECHECK_FAILED"
		case down:
			// 长时间休眠后仅发送最近一个到期提醒。
			for i, x := range parts(p.Steps) {
				d, _ := time.ParseDuration(x)
				if i >= s.Step && now.Sub(s.Since)-excluded >= d {
					s.Step = i + 1
					s.LastAlert = now
					ev.Kind = reminder
				}
			}
		}
	} else {
		ev.Detail = fmt.Sprintf("RTT %.1f ms", float64(r.RTT)/1e6)
		switch s.Status {
		case up:
			if r.RTT > time.Duration(p.Slow)*time.Millisecond {
				ev.Kind = jitter
			}
		case retry:
			ev.Kind = jitter
			ev.Detail = fmt.Sprintf("失败 %d 次后恢复 · %s", s.Fail, ev.Detail)
			s = State{Status: up}
		case down:
			s.Status = checking
			s.OK = 1
			ev.Kind = checking
		case checking:
			s.OK++
			if s.OK >= p.Successes {
				ev.Kind = recovery
				s = State{Status: up}
			}
		}
	}
	if ev.Start.IsZero() {
		ev.Start = now
	}
	ev.Duration = max(0, now.Sub(ev.Start)-excluded)
	return s, ev
}
