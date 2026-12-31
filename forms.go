package main

import (
	"context"
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"runtime"
	"strconv"
	"strings"
)

var policyLabels = []string{"正常间隔 (ms)", "重试间隔 (ms)", "断网跟踪 (ms)", "恢复复检 (ms)", "单次超时 (ms)", "连续失败次数", "连续恢复次数", "延迟阈值 (ms)", "提醒阶梯"}

type form map[string]*ui.Signal[string]

func (f form) put(key, v string) {
	if x := f[key]; x != nil {
		x.Set(v)
	} else {
		f[key] = ui.NewSignal(v)
	}
}
func (f form) get(key string) string { return strings.TrimSpace(f[key].Peek()) }
func (f form) field(k, hint string) {
	ui.Row().Style(bar).Children(func() {
		cell(k, 175)
		ui.TextInput(f[k]).Label(k).Placeholder(hint).Style(s.Grow(1))
	})
}
func (f form) setPolicy(p Policy) {
	for i, x := range p.fields() {
		f.put(policyLabels[i], strconv.Itoa(*x))
	}
	f.put("提醒阶梯", p.Steps)
}
func (f form) policyFields() {
	for _, k := range policyLabels {
		f.field(k, "")
	}
}
func (f form) number(k string) (int, error) {
	v, e := strconv.Atoi(f.get(k))
	if e != nil || v < 0 {
		return 0, fmt.Errorf("%s 数值无效", k)
	}
	return v, nil
}
func (f form) policy() (Policy, error) {
	p := Policy{Steps: f.get("提醒阶梯")}
	for i, x := range p.fields() {
		v, e := f.number(policyLabels[i])
		if e != nil {
			return p, e
		}
		*x = v
	}
	return p, nil
}

type webhookResult struct {
	message string
	ok      bool
}

type webhookForm struct {
	address, secret  *ui.Signal[string]
	enabled, pending *ui.Signal[bool]
	result           *ui.Signal[webhookResult]
}

func newWebhookForm(d endpoint) webhookForm {
	return webhookForm{
		address: ui.NewSignal(d.URL), secret: ui.NewSignal(d.Secret), enabled: ui.NewSignal(d.Enabled),
		pending: ui.NewSignal(false), result: ui.NewSignal(webhookResult{}),
	}
}

func (h webhookForm) endpoint() endpoint {
	return endpoint{URL: strings.TrimSpace(h.address.Peek()), Secret: strings.TrimSpace(h.secret.Peek()), Enabled: h.enabled.Peek()}
}

var webhookButtonSize = s.Of(s.Width(68), s.Height(32), s.PaddingX(6))

func (h webhookForm) testButton(label string) {
	ctx := ui.Current()
	ui.Button(func() string {
		if h.pending.Get() {
			return "发送中…"
		}
		return "测试"
	}).Label("测试 " + label).Style(webhookButtonSize).Disabled(h.pending).OnClick(func() {
		d := h.endpoint()
		if !d.validURL() {
			h.result.Set(webhookResult{message: "请输入有效的 HTTP 或 HTTPS 地址"})
			return
		}
		h.result.Set(webhookResult{})
		h.pending.Set(true)
		go func() {
			err := post(context.Background(), d, appName+" · Webhook 测试", "这是一条测试消息，用于验证通知配置，无需处理。", false)
			ctx.Post(func() {
				h.pending.Set(false)
				current := h.endpoint()
				if current.URL != d.URL || current.Secret != d.Secret {
					return
				}
				if err != nil {
					h.result.Set(webhookResult{message: "测试失败 · " + err.Error()})
					return
				}
				h.result.Set(webhookResult{message: "测试消息已发送", ok: true})
			})
		}()
	})
}

func (a *Desktop) settings() {
	c := a.m.config()
	f := form{}
	level := ui.NewSignal(c.LogLevel)
	f.put("最大并发", c.workerText())
	nums := []string{"聚合窗口 (秒)", "抖动保留 (天)", "其他事件保留 (天)", "运行日志保留 (天)"}
	ptrs := []*int{&c.Window, &c.JitterDays, &c.EventDays, &c.LogDays}
	for i, k := range nums {
		f.put(k, strconv.Itoa(*ptrs[i]))
	}
	var hooks []webhookForm
	for _, d := range c.Webhooks {
		hooks = append(hooks, newWebhookForm(d))
	}
	count := ui.NewSignal(len(hooks))
	a.m.mu.Lock()
	legacy := a.m.legacyGateways
	a.m.mu.Unlock()
	if legacy != "" {
		c.Gateway = legacy
	}
	f.put("接入网关", c.Gateway)
	f.put("中断重试间隔 (分钟)", strconv.Itoa(c.GatewayRetry))
	f.put("定时报表", c.Reports)
	ui.Row().Style(bar).Children(func() {
		heading("系统设置")
		spacer()
		ui.PrimaryButton("保存并应用").OnClick(func() {
			if err := c.setWorkers(f.get("最大并发")); err != nil {
				a.feedback(err, "")
				return
			}
			for i, k := range nums {
				v, e := f.number(k)
				if e != nil {
					a.feedback(e, "")
					return
				}
				*ptrs[i] = v
			}
			c.LogLevel = level.Peek()
			c.Webhooks = nil
			for _, h := range hooks {
				c.Webhooks = append(c.Webhooks, h.endpoint())
			}
			c.Gateway = f.get("接入网关")
			interval, err := f.number("中断重试间隔 (分钟)")
			if err != nil {
				a.feedback(err, "")
				return
			}
			c.GatewayRetry = interval
			c.Reports = f.get("定时报表")
			a.feedback(a.m.configure(c), "系统设置已生效")
		})
	})
	ui.ScrollView().Style(s.Grow(1)).Children(func() {
		ui.Column().Style(paper, s.Width(s.Fill)).Children(func() {
			heading("资源与保留周期")
			f.field("最大并发", "例如 32 或 4*cpu")
			ui.Text(func() string {
				preview := Config{}
				if preview.setWorkers(f["最大并发"].Get()) != nil {
					return "请输入整数或 CPU 倍数，例如 4*cpu"
				}
				return fmt.Sprintf("本机 %d 个逻辑处理器，实际并发上限 %d（最多 %d）", runtime.NumCPU(), preview.workerLimit(), maxWorkers)
			}).Style(muted)
			for _, k := range nums {
				f.field(k, "")
			}
			ui.Row().Style(bar).Children(func() {
				cell("运行日志等级", 175)
				ui.SelectNamed(level, func() []string { return []string{"error", "warning", "info", "debug"} }, strings.ToUpper).Label("运行日志等级").Style(s.Width(155))
				ui.Button("导出运行日志").OnClick(a.exportLogs)
			})
			ui.Text(func() string {
				return map[string]string{
					"error":   "仅记录确认断网、网关中断和程序错误。",
					"warning": "默认。另记录首次丢包进入重试、复检失败和通知发送失败。",
					"info":    "另记录抖动、恢复、复检和持续断网提醒。",
					"debug":   "逐次记录探测结果，日志量大，建议仅在排查时使用。",
				}[level.Get()]
			}).Style(muted)
			a.gatewayFields(f)
			heading("外部通知与报表")
			f.field("定时报表", "08:30,17:30，留空关闭")
			ui.Row().Style(bar).Children(func() {
				ui.Button("添加 Webhook").OnClick(func() {
					hooks = append(hooks, newWebhookForm(endpoint{Enabled: true}))
					count.Set(len(hooks))
				})
				ui.Text("地址和密钥明文保存在本机数据库，保存并应用后生效。").Style(muted)
			})
			ui.DynamicOn(count.Get, func(n int) {
				for i, h := range hooks[:n] {
					label := fmt.Sprintf("Webhook %d", i+1)
					clearResult := func() { h.result.Set(webhookResult{}) }
					ui.Row().Style(bar).Children(func() {
						ui.Switch(h.enabled, "启用").Label(label + " 启用")
						ui.TextInput(h.address).OnChange(clearResult).Label(label + " 地址").Placeholder("Webhook 地址（HTTP 或 HTTPS）").Style(s.Grow(1))
						ui.TextInput(h.secret).OnChange(clearResult).Password(true).Label(label + " 签名密钥").Placeholder("签名密钥（可选）").Style(s.Width(190))
						h.testButton(label)
						ui.Button("删除").Label("删除 "+label).Style(webhookButtonSize, pauseStyle, s.BorderWidth(0)).OnClick(func() {
							hooks = append(hooks[:i], hooks[i+1:]...)
							count.Set(len(hooks))
						})
					})
					ui.DynamicOn(h.result.Get, func(r webhookResult) {
						if r.message == "" {
							return
						}
						color := colors[2]
						if r.ok {
							color = colors[0]
						}
						ui.Text(r.message).Style(s.TextColor(color))
					})
				}
			})
		})
		settingsFooter()
	})
}

func settingsFooter() {
	const author = "StevenModin"
	const profile = "https://github.com/" + author
	link := s.Of(muted, s.Hover(s.TextColor(violetText)))
	ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Align(s.Center), s.Gap(5),
		s.Padding(16), s.FontSize(12), muted).Children(func() {
		ui.Text(appName + "  ·  by")
		ui.Link(author, profile).Style(link)
		ui.Text("·")
		ui.Link("GitHub ↗", profile+"/NetPulse").Style(link)
	})
}

func (a *Desktop) gatewayFields(f form) {
	ctx := ui.Current()
	type result struct {
		ip, label, detail string
		pending, ok       bool
	}
	test := ui.NewSignal(result{})
	current := func() result {
		r := test.Get()
		if r.ip != strings.TrimSpace(f["接入网关"].Get()) {
			return result{}
		}
		return r
	}
	run := func() {
		if test.Peek().pending {
			return
		}
		ip := f.get("接入网关")
		if err := validateGateway(ip); err != nil {
			test.Set(result{ip: ip, label: "地址无效", detail: err.Error()})
			return
		}
		test.Set(result{ip: ip, label: "正在测试…", pending: true})
		go func() {
			r := a.m.probeFn(ip, a.m.defaultPolicy().Timeout)
			out := result{ip: ip}
			switch {
			case r.Err != nil:
				out.label, out.detail = "探测错误", r.Err.Error()
			case r.Reason != "":
				out.label, out.detail = "不可达", r.Reason
			default:
				out.ok = true
				out.label = fmt.Sprintf("%s 可达 · %.1f ms", ip, float64(r.RTT)/1e6)
			}
			ctx.Post(func() { test.Set(out) })
		}()
	}
	ui.Row().Style(bar, s.Width(s.Fill), s.Height(32)).Children(func() {
		heading("接入网关")
		spacer()
		ui.DynamicOn(current, func(r result) {
			if r.label == "" {
				return
			}
			fg, bg := pauseText, pauseBackground
			if r.pending {
				fg, bg = s.Palette.TextMuted, canvas
			} else if r.ok {
				fg, bg = startText, startBackground
			}
			ui.Row().Style(s.Align(s.Center), s.Height(32), s.Radius(16), s.PaddingX(10), s.Gap(6), s.Background(bg)).Children(func() {
				ui.Column().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(fg))
				ui.Text(r.label).Style(s.TextColor(fg), s.FontSize(13), s.FontWeight(s.Bold), s.SingleLine(true))
			})
		})
	})
	ui.Row().Style(bar).Children(func() {
		cell("网关 IP", 175)
		ui.TextInput(f["接入网关"]).Label("接入网关").Placeholder("可选，留空时从本机直接探测所有启用节点").Style(s.Grow(1))
		ui.Button("测试连通性").OnClick(run)
	})
	ui.DynamicOn(func() string { return current().detail }, func(detail string) {
		if detail != "" {
			ui.Text(detail).Style(muted)
		}
	})
	f.field("中断重试间隔 (分钟)", "1–1440")
}

func (a *Desktop) editor() {
	n := a.editing
	old := n.IP
	f := form{}
	f.put("节点名称", n.Name)
	f.put("IP 地址", n.IP)
	f.put("应急接口", n.Port)
	enabled := ui.NewSignal(n.Enabled)
	binding := ui.NewSignal(strconv.FormatInt(n.PolicyID, 10))
	creating := ui.NewSignal(false)
	newForm := form{}
	newForm.put("策略名称", "")
	newForm.setPolicy(a.m.defaultPolicy())
	ui.Row().Style(bar).Children(func() {
		if old == "" {
			heading("新增节点")
		} else {
			heading("编辑节点")
		}
		spacer()
		ui.Button("取消").OnClick(func() { a.nav(1) })
		ui.PrimaryButton("保存节点").Disabled(creating).OnClick(func() {
			id, err := strconv.ParseInt(binding.Peek(), 10, 64)
			if err != nil {
				a.message.Set("请选择有效策略")
				return
			}
			n.IP, n.Name, n.Port, n.PolicyID, n.Enabled = f.get("IP 地址"), f.get("节点名称"), f.get("应急接口"), id, enabled.Peek()
			if err := a.m.change(old, []Node{n}); err != nil {
				a.feedback(err, "")
				return
			}
			a.nav(1)
			a.feedback(nil, "节点已保存")
		})
	})
	ui.ScrollView().Style(s.Grow(1)).Children(func() {
		ui.Column().Style(paper, s.Width(s.Fill)).Children(func() {
			ui.Switch(enabled, "启用探测")
			f.field("节点名称", "留空使用 IP")
			f.field("IP 地址", "IPv4 / IPv6")
			f.field("应急接口", "可选")
			heading("绑定策略")
			ui.Text("修改策略会影响所有绑定它的节点，可在策略管理中统一维护。").Style(muted)
			ui.Row().Style(bar).Children(func() {
				ui.SelectNamed(binding, func() []string {
					var options []string
					for _, p := range a.snap.Get().Policies {
						options = append(options, strconv.FormatInt(p.ID, 10))
					}
					return options
				}, func(id string) string {
					for _, p := range a.snap.Get().Policies {
						if strconv.FormatInt(p.ID, 10) == id {
							return p.Name
						}
					}
					return "请选择策略"
				}).Label("节点策略").Style(s.Grow(1))
				ui.Button("新建策略").OnClick(func() { creating.Set(true) })
			})
			ui.Show(creating, func() {
				ui.Column().Style(paper, s.Width(s.Fill)).Children(func() {
					heading("新建并绑定策略")
					newForm.field("策略名称", "填写便于识别的名称")
					policyPresets(newForm)
					newForm.policyFields()
					ui.Row().Style(bar).Children(func() {
						ui.Button("取消新建").OnClick(func() { creating.Set(false) })
						ui.PrimaryButton("保存并绑定策略").OnClick(func() {
							p, err := newForm.policy()
							if err != nil {
								a.feedback(err, "")
								return
							}
							saved, err := a.m.savePolicy(newPolicyID, newForm.get("策略名称"), p)
							if err != nil {
								a.feedback(err, "")
								return
							}
							a.feedback(nil, "策略已加入策略管理，请保存节点以应用绑定")
							binding.Set(strconv.FormatInt(saved.ID, 10))
							creating.Set(false)
						})
					})
				})
			})
		})
	})
}
