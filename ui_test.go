package main

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestLogPagination(t *testing.T) {
	m := testMonitor(t)
	must(t, transaction(m.db, func(tx *sql.Tx) error {
		for i := 1; i <= 300; i++ {
			ev := Event{Kind: outage, Name: fmt.Sprintf("node-%03d", i), At: time.Unix(int64(i), 0)}
			if i <= 100 {
				ev.Kind = recovery
			}
			if _, err := tx.Exec("INSERT INTO events(kind,at,data) VALUES(?,?,?)", ev.Kind, i, encode(ev)); err != nil {
				return err
			}
		}
		return nil
	}))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(2)
	v := ui.NewTester(a.view, 1100, 620)
	defer v.Close()
	v.Frame()
	click := func(label string) {
		t.Helper()
		must(t, v.Click(label))
		v.Frame()
	}
	check := func(page, pages int, first string) {
		t.Helper()
		label := fmt.Sprintf("第 %d / %d 页", page, pages)
		if pages == 0 {
			label = "暂无记录"
		}
		for _, text := range []string{label, first} {
			if _, ok := v.Find(text); !ok {
				t.Fatalf("missing %s: %s", text, a.message.Peek())
			}
		}
		for label, disabled := range map[string]bool{"上一页": page <= 1, "下一页": page >= pages, "跳转": pages < 2} {
			b, ok := v.AccessByRole(ui.RoleButton, label)
			if !ok || b.Disabled != disabled || b.Bounds.X+b.Bounds.W > 1100 || b.Bounds.Y+b.Bounds.H > 620 {
				t.Fatalf("%s: %+v", label, b)
			}
		}
	}
	check(1, 3, "node-300")
	v.Scroll(ui.Point{X: 600, Y: 340}, 0, 900)
	v.Frame()
	click("跳转页码")
	v.Type("3")
	click("跳转")
	check(3, 3, "node-100")
	click("上一页")
	check(2, 3, "node-200")
	click("断网告警")
	check(1, 2, "node-300")
	click("跳转页码")
	v.Type("3")
	v.Key(0, ui.KeyEnter)
	v.Frame()
	check(1, 2, "请输入 1 至 2 之间的页码")
	click("跳转页码")
	v.Key(ui.Cmd, ui.KeyA)
	v.Type("2")
	v.Key(0, ui.KeyEnter)
	v.Frame()
	check(2, 2, "node-200")
	click("关键词")
	v.Type("node-125")
	click("查询 / 刷新")
	check(1, 1, "node-125")
	click("正式恢复")
	check(0, 0, "共 0 条  ·  每页 100 条")
	for _, label := range []string{"导出 CSV", "导出 LOG", "清空日志"} {
		if b, ok := v.AccessByRole(ui.RoleButton, label); !ok || b.Bounds.X+b.Bounds.W > 1100 {
			t.Fatalf("%s: %+v", label, b)
		}
	}
	click("断网告警")
	click("清空日志")
	click("取消")
	click("查询 / 刷新")
	check(1, 1, "node-125")
	click("清空日志")
	click("确认清空全部")
	check(0, 0, "已清空全部异常日志")
	all, err := history(m.db, "", "", 0, 1<<62, 1)
	must(t, err)
	if all.Total != 0 {
		t.Fatalf("剩余 %d 条异常日志", all.Total)
	}
}

func TestPolicyActions(t *testing.T) {
	m := testMonitor(t)
	_, err := m.savePolicy(newPolicyID, "测试策略", preset(1))
	must(t, err)
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(3)
	v := ui.NewTester(a.view, 1200, 780)
	defer v.Close()
	v.Frame()

	click := func(label string) {
		t.Helper()
		button, ok := v.AccessByRole(ui.RoleButton, label)
		if !ok {
			t.Fatalf("missing button %s", label)
		}
		b := button.Bounds
		v.ClickAt(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
		v.Frame()
	}
	if _, ok := v.AccessByRole(ui.RoleButton, "删除策略 "+defaultPolicyName); ok {
		t.Fatal("default policy has a delete button")
	}
	click("编辑策略 测试策略")
	if _, ok := v.Find("删除策略"); ok {
		t.Fatal("editor still offers deletion")
	}
	click("取消")
	click("删除策略 测试策略")
	if _, ok := v.Find("确认删除"); !ok || len(m.snapshot(true).Policies) != 2 {
		t.Fatal("expected confirmation before deletion")
	}
	click("删除策略 测试策略")
	if policies := a.snap.Peek().Policies; len(policies) != 1 || policies[0].ID != 0 {
		t.Fatalf("unexpected policies after deletion: %+v", policies)
	}
}

func TestTableColumnResize(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{Name: "resize-node", IP: "192.0.2.1", Enabled: true}}))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	v := ui.NewTester(a.view, 1200, 780)
	defer v.Close()

	for page, title := range []string{"状态", "状态", "发生时间", "策略名称"} {
		a.page.Set(page)
		v.Frame()
		head, ok := v.AccessByRole(ui.RoleColumnHeader, title)
		if !ok {
			t.Fatalf("page %d: missing header %s", page, title)
		}
		before := head.Bounds
		at := ui.Point{X: before.X + before.W - 2, Y: before.Y + before.H/2}
		v.Press(at, 0)
		at.X += 40
		v.MoveTo(at)
		v.Release(at)
		v.Frame()
		head, _ = v.AccessByRole(ui.RoleColumnHeader, title)
		if head.Bounds.W != before.W+40 || a.tables[page].Peek().Widths[title] != before.W+40 {
			t.Fatalf("page %d: resize failed: before=%v after=%v layout=%+v", page, before, head.Bounds, a.tables[page].Peek())
		}
		if page < 2 {
			nameHead, _ := v.AccessByRole(ui.RoleColumnHeader, "节点名称")
			name, ok := v.Find("resize-node")
			if !ok || name.X < nameHead.Bounds.X || name.X >= nameHead.Bounds.X+nameHead.Bounds.W {
				t.Fatalf("page %d: data does not follow header: cell=%v header=%v", page, name, nameHead.Bounds)
			}
		}
		a.snap.Set(m.snapshot(true))
		v.Frame()
		a.page.Set(6)
		v.Frame()
		a.page.Set(page)
		v.Frame()
		head, _ = v.AccessByRole(ui.RoleColumnHeader, title)
		if head.Bounds.W != before.W+40 {
			t.Fatalf("page %d: column width lost after refresh or navigation", page)
		}
	}
}
