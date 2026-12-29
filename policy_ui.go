package main

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func policyPresets(f form) {
	ui.Row().Style(bar).Children(func() {
		ui.Text("填入预设").Style(muted)
		for i, name := range []string{"省资源", "均衡", "敏感"} {
			ui.Button(name).OnClick(func() { f.setPolicy(preset(i)) })
		}
	})
}

func (a *Desktop) editPolicy(p SavedPolicy) {
	a.editingPolicy = p
	a.nav(5)
}

func (a *Desktop) policyManager() {
	confirmID := ui.NewSignal(int64(0))
	ui.Row().Style(bar).Children(func() {
		heading("策略管理")
		spacer()
		ui.PrimaryButton("新建策略").OnClick(func() {
			a.editPolicy(SavedPolicy{ID: newPolicyID, Policy: a.m.defaultPolicy()})
		})
	})
	ui.Text("新节点默认使用全局默认策略。编辑策略后，所有绑定节点随之生效；正在使用的策略需先解除绑定才能删除。").Style(muted)
	columns := []ui.TableColumn{
		{Title: "策略名称", MinWidth: 160},
		{Title: "绑定节点", Width: 100, MinWidth: 80},
		{Title: "正常间隔", Width: 130, MinWidth: 100},
		{Title: "重试间隔", Width: 130, MinWidth: 100},
		{Title: "单次超时", Width: 130, MinWidth: 100},
		{Title: "操作", Width: 176, MinWidth: 168},
	}
	ui.Table(func() []SavedPolicy { return a.snap.Get().Policies }, func(p SavedPolicy) int64 { return p.ID }, columns, func(p SavedPolicy, col int) {
		weight := s.Regular
		if p.ID == 0 {
			weight = s.Bold
		}
		var value string
		switch col {
		case 0:
			value = p.Name
		case 1:
			value = fmt.Sprint(p.Nodes)
		case 2:
			value = fmt.Sprintf("%d ms", p.Normal)
		case 3:
			value = fmt.Sprintf("%d ms", p.Retry)
		case 4:
			value = fmt.Sprintf("%d ms", p.Timeout)
		case 5:
			ui.Row().Style(bar).Children(func() {
				ui.Button("编辑").Label("编辑策略 " + p.Name).Style(s.FontWeight(s.Regular)).OnClick(func() { a.editPolicy(p) })
				if p.ID == 0 {
					return
				}
				ui.Button(func() string {
					if confirmID.Get() == p.ID {
						return "确认删除"
					}
					return "删除"
				}).Label("删除策略 "+p.Name).Style(pauseStyle, s.BorderWidth(0)).Disabled(p.Nodes > 0).OnClick(func() {
					if confirmID.Peek() != p.ID {
						confirmID.Set(p.ID)
						return
					}
					confirmID.Set(0)
					a.feedback(a.m.deletePolicy(p.ID), "策略已删除")
				})
			})
			return
		}
		ui.Text(value).Style(s.SingleLine(true), s.FontWeight(weight))
	}).Columns(a.tables[3]).RowHeight(42).Style(s.Grow(1), s.Width(s.Fill))
}

func (a *Desktop) policyEditor() {
	p := a.editingPolicy
	f := form{}
	f.put("策略名称", p.Name)
	f.setPolicy(p.Policy)
	ui.Row().Style(bar).Children(func() {
		if p.ID == newPolicyID {
			heading("新建策略")
		} else {
			heading("编辑策略")
		}
		spacer()
		ui.Button("取消").OnClick(func() { a.nav(3) })
		ui.PrimaryButton("保存策略").OnClick(func() {
			value, err := f.policy()
			if err != nil {
				a.feedback(err, "")
				return
			}
			if _, err := a.m.savePolicy(p.ID, f.get("策略名称"), value); err != nil {
				a.feedback(err, "")
				return
			}
			a.nav(3)
			a.feedback(nil, "策略已保存，所有绑定节点已生效")
		})
	})
	ui.ScrollView().Style(s.Grow(1)).Children(func() {
		ui.Column().Style(paper, s.Width(s.Fill)).Children(func() {
			if p.ID == 0 {
				heading(defaultPolicyName)
				ui.Text("全局默认策略始终保留，新节点默认绑定此策略。").Style(muted)
			} else {
				f.field("策略名称", "填写便于识别的名称")
			}
			if p.ID != newPolicyID {
				ui.Text(fmt.Sprintf("当前绑定 %d 个节点，修改参数后共同生效。", p.Nodes)).Style(muted)
			}
			policyPresets(f)
			ui.Text("所有参数均为完整配置。提醒阶梯如 15m,1h,4h，留空关闭提醒。").Style(muted)
			f.policyFields()
		})
	})
}
