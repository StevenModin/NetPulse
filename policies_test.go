package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestSharedPolicies(t *testing.T) {
	m := testMonitor(t)
	custom, err := m.savePolicy(newPolicyID, "链路策略", preset(2))
	must(t, err)
	nodes := []Node{
		{IP: "192.0.2.1", Enabled: true},
		{IP: "192.0.2.2", Enabled: true, PolicyID: custom.ID},
		{IP: "192.0.2.3", PolicyID: custom.ID},
	}
	must(t, m.change("", nodes))
	if got := m.snapshot(true).Policies; len(got) != 2 || got[0].Nodes != 1 || got[1].Nodes != 2 {
		t.Fatalf("策略绑定计数错误：%+v", got)
	}
	last := time.Now()
	m.nodes[nodes[1].IP].Last = last
	changed := preset(0)
	_, err = m.savePolicy(custom.ID, "链路策略已改名", changed)
	must(t, err)
	for _, n := range nodes[1:] {
		if m.policy(n) != changed {
			t.Fatal("共享策略未同时生效")
		}
	}
	if !m.nodes[nodes[1].IP].due.Equal(last.Add(time.Duration(changed.Normal) * time.Millisecond)) {
		t.Fatal("修改策略后未更新后续调度")
	}
	if m.policy(nodes[0]) != preset(1) {
		t.Fatal("自定义策略修改影响了默认策略")
	}
	_, err = m.savePolicy(0, defaultPolicyName, preset(2))
	must(t, err)
	must(t, m.configure(defaults()))
	if m.policy(nodes[0]) != preset(2) || m.policy(nodes[1]) != changed {
		t.Fatal("默认策略或系统设置影响了独立策略")
	}

	// 重新加载独立的监控对象，验证名称、参数和节点绑定均来自数据库。
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if len(reloaded.policies) != 2 || reloaded.defaultPolicy() != preset(2) {
		t.Fatal("策略未持久化或启动覆盖了默认策略")
	}
	for _, n := range nodes {
		if reloaded.nodes[n.IP].PolicyID != n.PolicyID || reloaded.policy(n) != m.policy(n) {
			t.Fatal("重启后策略绑定或参数丢失")
		}
	}
	if reloaded.snapshot(true).Rows[0].PolicyName == "" {
		t.Fatal("节点未展示策略名称")
	}
	if m.deletePolicy(0) == nil || m.deletePolicy(custom.ID) == nil {
		t.Fatal("默认策略或正在使用的策略被删除")
	}
	for _, n := range nodes[1:] {
		n.PolicyID = 0
		must(t, m.change(n.IP, []Node{n}))
	}
	must(t, m.deletePolicy(custom.ID))
	if err := m.change(nodes[0].IP, []Node{{IP: nodes[0].IP, PolicyID: custom.ID}}); err == nil {
		t.Fatal("节点绑定了已删除的策略")
	}
	if m.nodes[nodes[0].IP].PolicyID != 0 || !m.nodes[nodes[0].IP].Enabled {
		t.Fatal("无效绑定更改了现有节点")
	}
	newer, err := m.savePolicy(newPolicyID, custom.Name, preset(1))
	must(t, err)
	if newer.ID <= custom.ID {
		t.Fatal("删除的策略 ID 被重复使用")
	}
}

func TestPolicyValidationAndWriteFailures(t *testing.T) {
	m := testMonitor(t)
	p, err := m.savePolicy(newPolicyID, "专用策略", preset(1))
	must(t, err)
	for _, name := range []string{"", "  ", defaultPolicyName, " 专用策略 "} {
		if _, err := m.savePolicy(newPolicyID, name, preset(1)); err == nil {
			t.Fatalf("接受了无效或重复名称：%q", name)
		}
	}
	if _, err := m.savePolicy(999, "不存在", preset(1)); err == nil {
		t.Fatal("编辑了不存在的策略")
	}
	_, err = m.db.Exec(`CREATE TRIGGER reject_policy_update BEFORE UPDATE ON policies
		BEGIN SELECT RAISE(ABORT, 'write failed'); END`)
	must(t, err)
	if _, err := m.savePolicy(p.ID, "更名", preset(2)); err == nil || m.policies[p.ID] != p {
		t.Fatal("策略写入失败后内存已改变")
	}
	_, err = m.db.Exec(`CREATE TRIGGER reject_policy_delete BEFORE DELETE ON policies
		BEGIN SELECT RAISE(ABORT, 'delete failed'); END`)
	must(t, err)
	if m.deletePolicy(p.ID) == nil || m.policies[p.ID] != p {
		t.Fatal("策略删除失败后内存已改变")
	}
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if reloaded.policies[p.ID] != p {
		t.Fatal("策略写入失败后数据库已改变")
	}
}

func TestNodePolicyWorkflow(t *testing.T) {
	m := testMonitor(t)
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	v := ui.NewTester(a.view, 1200, 1000)
	defer v.Close()
	click := func(name string) {
		t.Helper()
		must(t, v.Click(name))
		v.Frame()
	}
	fill := func(label, value string) {
		t.Helper()
		click(label)
		v.Key(ui.Cmd, ui.KeyA)
		v.Type(value)
		v.Frame()
	}

	click("策略管理")
	click("新建策略")
	fill("策略名称", "共享链路")
	click("敏感")
	click("保存策略")
	if len(m.policies) != 2 || a.page.Peek() != 3 {
		t.Fatalf("策略管理创建失败：%s", a.message.Peek())
	}
	click("节点管理")
	click("新增节点")
	if got, _ := v.AccessNamed("节点策略"); got.Value != defaultPolicyName {
		t.Fatalf("新节点未默认绑定全局策略：%+v", got)
	}
	fill("IP 地址", "192.0.2.1")
	click("节点策略")
	click("共享链路")
	click("保存节点")
	if m.policy(m.nodes["192.0.2.1"].Node) != preset(2) {
		t.Fatal("选择已有策略未生效")
	}
	click("新增节点")
	fill("IP 地址", "192.0.2.2")
	click("新建策略")
	fill("策略名称", "节点中新建")
	v.Scroll(ui.Point{X: 800, Y: 600}, 0, 1200)
	v.Frame()
	click("保存并绑定策略")
	click("保存节点")
	n, ok := m.nodes["192.0.2.2"]
	if !ok || n.PolicyID == 0 || m.policies[n.PolicyID].Name != "节点中新建" {
		t.Fatalf("节点中新建策略未绑定：%s", a.message.Peek())
	}
	click("策略管理")
	if _, ok := v.Find("节点中新建"); !ok {
		t.Fatal("节点中新建的策略未在管理中显示")
	}
	if info, ok := v.AccessNamed("删除策略 节点中新建"); !ok || !info.Disabled {
		t.Fatal("正在使用的策略仍可点击删除")
	}
	click("编辑策略 节点中新建")
	fill("策略名称", "统一维护")
	click("省资源")
	click("保存策略")
	if m.policy(n.Node) != preset(0) || m.policies[n.PolicyID].Name != "统一维护" {
		t.Fatal("管理页编辑未作用于已绑定的节点")
	}
}
