package main

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func testMonitor(t *testing.T) *Monitor {
	db, e := openDB(filepath.Join(t.TempDir(), "test.db"))
	must(t, e)
	t.Cleanup(func() { db.Close() })
	m := &Monitor{db: db, nodes: map[string]*target{}}
	must(t, m.load())
	return m
}
func TestTransitions(t *testing.T) {
	p := preset(1)
	s := State{Status: up}
	start := time.Now()
	fail := Result{Reason: "timeout"}
	ok := Result{RTT: 2 * time.Millisecond}
	for i, x := range []struct {
		r            Result
		state, event string
	}{
		{fail, retry, retry}, {ok, up, jitter}, {Result{RTT: 200 * time.Millisecond}, up, ""}, {Result{RTT: 201 * time.Millisecond}, up, jitter},
		{fail, retry, retry}, {fail, retry, ""}, {fail, down, outage}, {fail, down, ""}, {ok, checking, checking}, {fail, down, "RECHECK_FAILED"}, {ok, checking, checking}, {ok, up, recovery},
	} {
		next, ev := s.next(p, x.r, start.Add(time.Duration(i)*time.Second))
		if next.Status != x.state || ev.Kind != x.event {
			t.Fatalf("step %d %+v %+v", i, next, ev)
		}
		if ev.Kind == recovery && ev.Duration != 7*time.Second {
			t.Fatal(ev)
		}
		s = next
	}
	if next, ev := s.next(p, Result{Err: errors.New("permissions")}, start); next != s || ev.Kind != "" {
		t.Fatal(next)
	}
}
func TestReminders(t *testing.T) {
	p := preset(1)
	now := time.Now()
	s := State{Status: down, Since: now}
	for i, d := range []int{14, 15, 16, 60, 240, 245} {
		n, e := s.next(p, Result{Reason: "loss"}, now.Add(time.Duration(d)*time.Minute))
		if (e.Kind == reminder) != (i == 1 || i == 3 || i == 4) {
			t.Fatal(e)
		}
		s = n
	}
	p.Steps = ""
	s.Step = 0
	if _, e := s.next(p, Result{Reason: "loss"}, now.Add(24*time.Hour)); e.Kind != "" {
		t.Fatal(e)
	}
}
func TestCSVTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.template.csv")
	must(t, saveNodeTemplate(path))
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	ns, err := readCSV(f)
	must(t, err)
	if len(ns) != 2 || ns[0].IP != "127.0.0.1" || ns[0].Name != "本机 IPv4" || ns[1].IP != "::1" ||
		!ns[0].Enabled || !ns[1].Enabled || ns[0].Port != "GE0/0/1" {
		t.Fatal(ns)
	}
}

func TestCSVEncoding(t *testing.T) {
	const header = "host,device_name,emergency_interface\r\n"
	const gbk = "::1,\xb1\xbe\xbb\xfa,GE0/0/1\r\n"
	const row = "::1,本机,GE0/0/1\r\n"
	for _, input := range []string{header + gbk, header + row, "\ufeff" + header + row} {
		ns, err := readCSV(strings.NewReader(input))
		must(t, err)
		path := filepath.Join(t.TempDir(), "nodes.csv")
		must(t, exportCSV(path, []Row{{Node: ns[0]}}))
		data, err := os.ReadFile(path)
		must(t, err)
		if string(data) != "\ufeff"+header+row {
			t.Fatalf("导出内容错误 %q", data)
		}
	}
	for _, input := range []string{"\ufeff" + header + gbk, header + "::1,\xff,\r\n"} {
		if _, err := readCSV(strings.NewReader(input)); err == nil {
			t.Fatal("应拒绝损坏的编码")
		}
	}
}

func TestCSVHeaders(t *testing.T) {
	ns, err := readCSV(strings.NewReader("HOST\n127.0.0.1\n"))
	must(t, err)
	if ns[0].Name != "127.0.0.1" || !ns[0].Enabled {
		t.Fatal(ns)
	}
	for _, input := range []string{"device_name\n设备\n", "host,ip\n::1,::2\n", "host,name,device_name\n::1,A,B\n"} {
		if _, err := readCSV(strings.NewReader(input)); err == nil {
			t.Errorf("应拒绝 %q", input)
		}
	}
}

func TestCSVAndPolicy(t *testing.T) {
	m := testMonitor(t)
	ns, e := readCSV(strings.NewReader("\ufeffip,name,enabled,emergency_interface\r\n127.0.0.1,\"测试,一\",是,eth0\r\n::1,备用,false,\r\n"))
	must(t, e)
	must(t, m.change("", ns))
	if len(m.queue) != 2 || !ns[1].Enabled || ns[0].Port != "eth0" {
		t.Fatal("旧版 enabled 列不应控制探测", ns)
	}
	_, e = m.setEnabled(map[string]bool{"::1": true}, false)
	must(t, e)
	if m.change("", ns) == nil || m.nodes["::1"].Enabled {
		t.Fatal("重复节点")
	}
	if _, e = readCSV(strings.NewReader("host\ninvalid\n")); e == nil {
		t.Fatal("错误地址")
	}
	f := filepath.Join(t.TempDir(), "nodes.csv")
	must(t, exportCSV(f, m.snapshot(true).Rows))
	b, e := os.ReadFile(f)
	must(t, e)
	if !strings.HasPrefix(string(b), "\ufeffhost,device_name,emergency_interface\r\n") {
		t.Fatalf("导出表头错误 %q", b)
	}
	out, e := readCSV(strings.NewReader(string(b)))
	must(t, e)
	if len(out) != 2 || !out[0].Enabled || !out[1].Enabled {
		t.Fatal(out)
	}
	c := defaults()
	for _, fn := range []func(*Config){func(c *Config) { c.Workers = 0 }, func(c *Config) { c.Window = -1 }} {
		x := c
		fn(&x)
		if m.configure(x) == nil {
			t.Fatal(x)
		}
	}
	for _, fn := range []func(*Policy){func(p *Policy) { p.Retry = p.Timeout }, func(p *Policy) { p.Check = 1 }, func(p *Policy) { p.Steps = "1h,2m" }} {
		p := preset(1)
		fn(&p)
		if _, err := m.savePolicy(newPolicyID, "invalid", p); err == nil {
			t.Fatal(p)
		}
	}
	n := ns[0]
	p := preset(1)
	p.Retry = 1800
	saved, err := m.savePolicy(newPolicyID, "custom", p)
	must(t, err)
	n.PolicyID = saved.ID
	must(t, m.change(n.IP, []Node{n}))
	must(t, c.setWorkers("8"))
	must(t, m.configure(c))
	if m.cfg.Workers != 8 || m.policy(n).Retry != 1800 {
		t.Fatal(c)
	}
}
func TestPersistentEvents(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{IP: "127.0.0.1", Enabled: true}}))
	start := time.Now().AddDate(0, 0, -100)
	apply := func(r Result, i int) {
		x := heap.Pop(&m.queue).(*target)
		m.complete(x, r, start.Add(time.Duration(i)*time.Second))
	}
	var writes, after int
	must(t, m.db.QueryRow("select total_changes()").Scan(&writes))
	apply(Result{}, 0)
	must(t, m.db.QueryRow("select total_changes()").Scan(&after))
	if writes != after {
		t.Fatal("普通成功发生写入")
	}
	apply(Result{RTT: time.Second}, 1)
	fail := Result{Reason: "timeout"}
	for i := 2; i <= 4; i++ {
		apply(fail, i)
	}
	m = &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, m.load())
	if m.queue[0].Status != down || m.queue[0].LastAlert.IsZero() {
		t.Fatal(m.queue[0])
	}
	apply(fail, 5)
	apply(Result{}, 6)
	apply(Result{}, 7)
	batches, e := pending(m.db, m.cfg, time.Now())
	must(t, e)
	if len(batches) != 2 {
		t.Fatal(batches)
	}
	must(t, cleanup(m.db, m.cfg, time.Now()))
	page, e := history(m.db, "", "", 0, 1<<62, 1)
	must(t, e)
	events := page.Rows
	if len(events) != 4 || events[0].Kind != recovery || events[0].Duration != 5*time.Second {
		t.Fatal(events)
	}
}
func TestAggregation(t *testing.T) {
	m := testMonitor(t)
	now := time.Now()
	for i := range 2 {
		must(t, m.change("", []Node{{IP: []string{"127.0.0.1", "::1"}[i], Enabled: true}}))
		x := heap.Pop(&m.queue).(*target)
		must(t, m.save(x, State{Status: down}, Event{Kind: outage, Start: now, At: now.Add(time.Duration(i) * time.Second)}))
	}
	b, e := pending(m.db, m.cfg, now.Add(time.Second))
	must(t, e)
	if len(b) > 0 {
		t.Fatal(b)
	}
	b, e = pending(m.db, m.cfg, now.Add(10*time.Second))
	must(t, e)
	if len(b) != 1 || len(b[0].Events) != 2 {
		t.Fatal(b)
	}
	must(t, settle(m.db, b[0], false))
	b, e = pending(m.db, m.cfg, now.Add(time.Hour))
	must(t, e)
	if len(b) != 0 {
		t.Fatal(b)
	}
}
func TestWebhook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"errcode":0}`)) }))
	defer srv.Close()
	must(t, post(context.Background(), endpoint{URL: srv.URL, Enabled: true}, "测试", "本机", true))
}
func TestBatchProbeRollback(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{IP: "::1", Enabled: true}, {IP: "::2", Enabled: true}}))
	_, err := m.db.Exec(`CREATE TRIGGER fail_second BEFORE UPDATE ON nodes
		WHEN EXISTS (SELECT 1 FROM nodes WHERE json_extract(data, '$.Enabled') = 0)
		BEGIN SELECT RAISE(ABORT, 'second update failed'); END`)
	must(t, err)
	if count, err := m.setEnabled(map[string]bool{"::1": true, "::2": true}, false); err == nil || count != 0 {
		t.Fatalf("写入失败应整批回滚，count=%d err=%v", count, err)
	}
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if len(m.queue) != 2 || len(reloaded.queue) != 2 {
		t.Fatal("回滚后调度或持久化状态异常")
	}
}

func TestBatchDeleteRollback(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{IP: "::1", Enabled: true}, {IP: "::2", Enabled: true}}))
	_, err := m.db.Exec(`CREATE TRIGGER fail_delete BEFORE DELETE ON nodes
		WHEN (SELECT count(*) FROM nodes)=1
		BEGIN SELECT RAISE(ABORT,'second delete failed'); END`)
	must(t, err)
	if m.deleteNodes(map[string]bool{"::1": true, "::2": true}) == nil {
		t.Fatal("删除失败应返回错误")
	}
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if len(m.queue) != 2 || len(reloaded.queue) != 2 {
		t.Fatal("删除失败应整批回滚")
	}
}

func TestBatchProbeControls(t *testing.T) {
	m := testMonitor(t)
	custom, err := m.savePolicy(newPolicyID, "west-policy", preset(1))
	must(t, err)
	must(t, m.change("", []Node{
		{IP: "192.0.2.1", Name: "west-1", Enabled: true, PolicyID: custom.ID},
		{IP: "192.0.2.2", Name: "west-2", Enabled: true},
		{IP: "192.0.2.3", Name: "east", Enabled: true},
	}))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(1)
	v := ui.NewTester(a.view, 1100, 620)
	defer v.Close()
	v.Frame()
	for _, label := range []string{"生成模板", "导入 CSV", "导出 CSV", "新增节点"} {
		if rect, ok := v.Find(label); !ok || rect.X+rect.W > 1100 {
			t.Fatalf("节点管理工具栏按钮未完整显示 %s %v", label, rect)
		}
	}
	click := func(label string) {
		t.Helper()
		must(t, v.Click(label))
		v.Frame()
	}
	v.SetDark(false)
	buttonPurple := func(label string) int {
		t.Helper()
		v.Advance(200 * time.Millisecond)
		rect, ok := v.Find(label)
		if !ok {
			t.Fatal(label)
		}
		c := v.Image().RGBAAt(int(rect.X)+8, int(rect.Center().Y))
		return int(c.B) - int(c.G)
	}
	active, disabled := buttonPurple("新增节点"), buttonPurple("启动探测")
	if active < 80 || disabled < 20 || active-disabled < 35 {
		t.Fatal("未选择节点时，禁用的启动探测应与新增节点明显区分")
	}
	click("选择 192.0.2.3")
	if buttonPurple("启动探测") != active {
		t.Fatal("选择节点后启动探测应恢复紫色")
	}
	click("搜索节点")
	v.Type("west")
	v.Frame()
	if _, ok := v.Find("已选 0 / 2 个节点"); !ok {
		t.Fatal("搜索应清空选择并更新结果数")
	}
	click("选择 192.0.2.1")
	a.snap.Set(m.snapshot(true))
	v.Frame()
	if _, ok := v.Find("已选 1 / 2 个节点"); !ok {
		t.Fatal("刷新后选择丢失")
	}
	click("全选当前结果")
	old := m.nodes["192.0.2.1"]
	click("关闭探测")
	m.complete(old, Result{Reason: "timeout"}, time.Now())
	if len(m.queue) != 1 || m.queue[0].Name != "east" {
		t.Fatal("关闭探测范围错误")
	}
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if len(reloaded.queue) != 1 || reloaded.nodes[old.IP].PolicyID != old.PolicyID {
		t.Fatal("批量设置未持久化或策略绑定丢失")
	}
	click("全选当前结果")
	click("启动探测")
	if len(m.queue) != 3 {
		t.Fatal("未恢复探测")
	}
	click("全选当前结果")
	click("删除节点")
	click("选择 192.0.2.1")
	click("删除节点")
	if len(m.nodes) != 3 {
		t.Fatal("改变选择后必须重新确认")
	}
	click("取消选择")
	click("全选当前结果")
	click("删除节点")
	click("确认删除 2 个节点")
	if len(m.nodes) != 1 || len(m.queue) != 1 || m.queue[0].Name != "east" {
		t.Fatal("应只删除筛选结果")
	}
	reloaded = &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if len(reloaded.nodes) != 1 || reloaded.nodes["192.0.2.3"] == nil {
		t.Fatal("删除未持久化")
	}
}

func TestOverviewStatusFilter(t *testing.T) {
	m := testMonitor(t)
	for i, state := range []string{up, retry, down, checking, up, up, down} {
		ip := fmt.Sprintf("192.0.2.%d", i+1)
		m.add(Node{IP: ip, Name: fmt.Sprintf("node-%d", i), Enabled: i != 6}, State{Status: state})
		if i != 4 {
			m.nodes[ip].Last = time.Now()
		}
	}
	m.nodes["192.0.2.6"].Error = "error"
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	if a.snap.Peek().Counts != [4]int{1, 1, 1, 1} {
		t.Fatal(a.snap.Peek().Counts)
	}
	v := ui.NewTester(a.view, 1200, 780)
	defer v.Close()
	v.Frame()
	click := func(label string) {
		t.Helper()
		must(t, v.Click(label))
		v.Frame()
	}
	check := func(want string) {
		t.Helper()
		for i := range 7 {
			_, found := v.Find(fmt.Sprintf("node-%d", i))
			if found != strings.Contains(want, fmt.Sprint(i)) {
				t.Fatalf("node-%d visible=%t, want nodes %s", i, found, want)
			}
		}
	}
	for i, label := range []string{"正常在线", "正在重试", "确认断网", "恢复复检"} {
		click(label)
		check(fmt.Sprint(i))
	}
	m.nodes["192.0.2.4"].Status = up
	a.snap.Set(m.snapshot(true))
	v.Frame()
	check("")
	click("恢复复检")
	check("012345")
	click("搜索节点")
	v.Type("node-3")
	v.Frame()
	click("正常在线")
	check("3")
	click("确认断网")
	check("")
	click("确认断网")
	check("3")
}

func TestScrollableNodeViews(t *testing.T) {
	m := testMonitor(t)
	var nodes []Node
	for i := 1; i <= 40; i++ {
		nodes = append(nodes, Node{IP: fmt.Sprintf("192.0.2.%d", i), Enabled: true})
	}
	must(t, m.change("", nodes))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	for _, width := range []int{1100, 1200} {
		v := ui.NewTester(a.view, float32(width), 620)
		for page := range 2 {
			a.page.Set(page)
			v.Frame()
			button, ok := v.Find("编辑")
			if !ok || int(button.X+button.W) > width-50 {
				t.Errorf("page=%d width=%d edit=%+v", page, width, button)
			}
			must(t, v.Click("编辑"))
			v.Frame()
			if a.page.Peek() != 4 {
				t.Fatal("编辑按钮不可点击")
			}
		}
		v.Close()
	}
}

func TestNativeViews(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{Name: "测试节点", IP: "127.0.0.1", Enabled: true}}))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.editingPolicy = a.snap.Peek().Policies[0]
	v := ui.NewTester(a.view, 1200, 780)
	defer v.Close()
	for i, k := range []string{"状态总览", "节点管理", "异常日志", "策略管理", "新增节点", "编辑策略", "系统设置"} {
		a.page.Set(i)
		v.Frame()
		if _, ok := v.Find(k); !ok {
			t.Errorf("missing %s", k)
		}
		for _, dark := range []bool{true, false} {
			v.SetDark(dark)
			v.SetWindowActive(false)
			v.Advance(200 * time.Millisecond)
			img := v.Image()
			toggle, ok := v.Find("切换暗色模式")
			if !ok || v.Checked("切换暗色模式") != dark {
				t.Fatal("开关状态与主题不一致")
			}
			x := int(toggle.X) + 10
			if !dark {
				x += 16
			}
			track := img.RGBAAt(x, int(toggle.Center().Y))
			if int(track.B)-int(track.G) < 20 || (track.G < 140) != dark {
				t.Errorf("暗色开关轨道颜色异常 dark=%t color=%v", dark, track)
			}
			for j, name := range []string{"状态总览", "节点管理", "异常日志", "策略管理", "系统设置"} {
				rect, ok := v.Find(name)
				if !ok {
					t.Fatal(name)
				}
				c := img.RGBAAt(30, int(rect.Center().Y))
				active := i
				if i == 4 {
					active = 1
				} else if i == 5 {
					active = 3
				} else if i == 6 {
					active = 4
				}
				theme := ui.LightTheme()
				if dark {
					theme = ui.DarkTheme()
				}
				bg := theme.Resolve(violet)
				selected := c.R == bg.R && c.G == bg.G && c.B == bg.B
				if selected != (active == j) {
					t.Errorf("page=%d dark=%t nav=%s color=%v", i, dark, name, c)
				}
			}
			v.SetWindowActive(true)
			for _, x := range []int{8, 180} {
				if (img.RGBAAt(x, 8).R < 128) != dark {
					t.Errorf("%s: theme mismatch at x=%d, dark=%t", k, x, dark)
				}
			}
			if dir := os.Getenv("OLT_PREVIEW"); dir != "" {
				suffix := ""
				if dark {
					suffix = "-dark"
				}
				f, e := os.Create(filepath.Join(dir, fmt.Sprintf("view%d%s.png", i, suffix)))
				must(t, e)
				must(t, png.Encode(f, img))
				must(t, f.Close())
			}
		}
	}
}
func TestLocalICMP(t *testing.T) {
	if os.Getenv("OLT_LOOPBACK") == "" {
		t.Skip("optional local ICMP")
	}
	for _, ip := range []string{"127.0.0.1", "::1"} {
		r := probe(ip, 1000)
		if r.Err != nil || r.Reason != "" {
			t.Errorf("%s %+v", ip, r)
		}
	}
}

func TestThemeRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	for _, want := range []mygo.ThemeSource{mygo.ThemeDark, mygo.ThemeLight} {
		db, err := openDB(path)
		must(t, err)
		must(t, saveTheme(db, want))
		m := &Monitor{db: db, nodes: map[string]*target{}}
		must(t, m.load())
		must(t, m.configure(defaults()))
		must(t, db.Close())

		db, err = openDB(path)
		must(t, err)
		got, err := loadTheme(db)
		must(t, err)
		must(t, db.Close())
		if got != want {
			t.Fatalf("重启后主题为 %s，期望 %s", got, want)
		}
	}
}

func TestMonitoringToggle(t *testing.T) {
	m := testMonitor(t)
	must(t, m.change("", []Node{{IP: "::1", Enabled: true}}))
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	v := ui.NewTester(a.view, 1100, 620)
	defer v.Close()
	a.setTheme = func(source mygo.ThemeSource) { v.SetDark(source == mygo.ThemeDark) }
	v.Frame()
	for _, label := range []string{"NetPulse", "Ping Anything", "暗色模式"} {
		if _, ok := v.Find(label); !ok {
			t.Fatal(label)
		}
	}
	v.SetDark(true)
	v.Frame()
	source, err := loadTheme(m.db)
	must(t, err)
	if source != mygo.ThemeSystem || !v.Checked("切换暗色模式") {
		t.Fatal("首次启动应跟随系统，不写入手动偏好")
	}
	for _, paused := range []bool{true, false, true, false} {
		v.Frame()
		label := "暂停"
		if paused {
			label = "启动"
		}
		rect, ok := v.Find(label)
		if !ok || m.snapshot(true).Paused != paused {
			t.Fatalf("期望按钮 %s，暂停状态 %v", label, paused)
		}
		for _, dark := range []bool{false, true} {
			v.SetDark(dark)
			v.Frame()
			want := mygo.ThemeDark
			if dark {
				want = mygo.ThemeLight
			}
			must(t, v.Click("切换暗色模式"))
			v.Frame()
			source, err := loadTheme(m.db)
			must(t, err)
			if source != want || v.Checked("切换暗色模式") == dark || m.snapshot(true).Paused != paused {
				t.Fatal("主题切换失败或改变了监控状态")
			}
			c := v.Image().RGBAAt(int(rect.X)+12, int(rect.Center().Y))
			if paused && c.G <= c.R || !paused && c.R <= c.G || (c.B < 128) == dark {
				t.Fatalf("%s 按钮颜色错误 dark=%v color=%v", label, dark, c)
			}
		}
		must(t, v.Click(label))
	}
}

func TestPool555(t *testing.T) {
	m := testMonitor(t)
	cfg := defaults()
	must(t, cfg.setWorkers("8"))
	must(t, m.configure(cfg))
	ns := make([]Node, 555)
	for i := range ns {
		ns[i] = Node{IP: fmt.Sprintf("192.0.%d.%d", i/250, i%250+1), Enabled: true}
	}
	must(t, m.change("", ns))
	for _, v := range m.queue {
		v.due = time.Time{}
	}
	var active, peak, count atomic.Int32
	m.probeFn = func(string, int) Result {
		n := active.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(2 * time.Millisecond)
		active.Add(-1)
		count.Add(1)
		return Result{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	done := make(chan struct{})
	go func() { m.run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	if count.Load() != 0 || active.Load() != 0 {
		t.Error("手动启动前不应派发探测")
	}
	m.toggleMonitoring()
	for count.Load() < 555 && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if peak.Load() > 8 || peak.Load() < 2 || count.Load() != 555 {
		t.Fatal(peak.Load(), count.Load())
	}
	t.Logf("完成 %d 个模拟节点，峰值并发 %d", count.Load(), peak.Load())
}
func TestCompactReport(t *testing.T) {
	m := testMonitor(t)
	now := time.Date(2026, 12, 31, 11, 30, 5, 0, time.Local)
	c := defaults()
	c.Reports = "11:30"
	const ip = "192.0.2.1"
	must(t, m.change("", []Node{{IP: ip, Enabled: true}}))
	m.paused = false
	m.trackCoverage(now.Add(-24 * time.Hour))
	m.nodes[ip].Status, m.nodes[ip].Last = up, now
	must(t, m.reportAt(now, c))
	list, err := pending(m.db, c, now)
	must(t, err)
	if len(list) != 1 {
		t.Fatal(list)
	}
	title, body := list[0].message()
	if title != "监控报表 · 全部正常" || body != "12-30 11:30 → 12-31 11:30\n\n节点状态  1 / 1 正常\n断网事件  0 次\n监控覆盖  100.00%" {
		t.Fatal(title, body)
	}
	must(t, settle(m.db, list[0], false))
	for i := range 2 {
		_, err := m.db.Exec("INSERT INTO events(ip,kind,at) VALUES(?,?,?)", ip, outage, now.Unix()+int64(i))
		must(t, err)
	}
	m.nodes[ip].Status = down
	next := now.Add(24 * time.Hour)
	must(t, m.reportAt(next, c))
	list, err = pending(m.db, c, next)
	must(t, err)
	if len(list) != 1 {
		t.Fatal(list)
	}
	title, body = list[0].message()
	if title != "监控报表 · 1 个节点异常" || body != "2026-12-31 11:30 → 2027-01-01 11:30\n\n节点状态  0 / 1 正常\n异常分布  断网 1\n断网事件  2 次 · 涉及 1 个节点\n监控覆盖  100.00%" {
		t.Fatal(title, body)
	}
}

func TestReportNodeSummary(t *testing.T) {
	for _, tc := range []struct {
		s              Snapshot
		status, detail string
	}{
		{Snapshot{Enabled: 555, Counts: [4]int{550, 2, 2, 1}}, "5 个节点异常", "异常分布  断网 2 · 重试 2 · 复检 1"},
		{Snapshot{Enabled: 2, Counts: [4]int{1}}, "1 个节点状态未知", "未知节点  1 个"},
		{Snapshot{Enabled: 3, Counts: [4]int{1, 1}}, "1 个节点异常", "异常分布  重试 1\n未知节点  1 个"},
		{Snapshot{}, "无启用节点", "节点状态  无启用节点"},
	} {
		status, detail := tc.s.reportNodes(true)
		if status != tc.status || !strings.Contains(detail, tc.detail) {
			t.Fatal(status, detail)
		}
	}
}

func TestReportAndRetry(t *testing.T) {
	m := testMonitor(t)
	c := defaults()
	c.Reports = "08:30"
	c.Window = 0
	now := time.Date(2026, 1, 1, 8, 30, 1, 0, time.Local)
	for range 2 {
		must(t, m.reportAt(now, c))
	}
	b, e := pending(m.db, c, now)
	must(t, e)
	if len(b) != 1 || len(b[0].IDs) != 1 {
		t.Fatal(b)
	}
	must(t, settle(m.db, b[0], true))
	b, e = pending(m.db, c, time.Now().Add(time.Minute))
	must(t, e)
	if len(b) != 1 || b[0].Attempt != 1 {
		t.Fatal(b)
	}
	title, body := b[0].message()
	if title != "监控报表 · 延迟补发 · 已暂停" || !strings.Contains(body, "节点状态  未知") || !strings.Contains(body, "监控覆盖  0.00%") {
		t.Fatal(title, body)
	}
}

func TestGatewaySidebar(t *testing.T) {
	m := testMonitor(t)
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(6)
	v := ui.NewTester(a.view, 1100, 620)
	defer v.Close()
	v.Frame()
	if _, ok := v.Find("网关状态"); ok {
		t.Fatal("直连模式不应显示网关状态")
	}
	must(t, v.Click("接入网关"))
	v.Type("192.0.2.1")
	v.Frame()
	if _, ok := v.Find("网关状态"); ok {
		t.Fatal("未保存的地址不应影响侧栏")
	}
	must(t, v.Click("保存并应用"))
	check := func(want string) {
		t.Helper()
		a.snap.Set(m.snapshot(true))
		v.Frame()
		gw, ok := v.Find("网关状态")
		monitor, visible := v.Find("监控状态")
		if !ok || !visible || gw.Y >= monitor.Y || a.snap.Peek().GatewayStatus != want {
			t.Fatalf("网关状态 %s, 实际 %+v", want, a.snap.Peek())
		}
	}
	check("未检测")
	m.toggleMonitoring()
	check("检测中")
	now := time.Now()
	m.gatewayResult(Result{}, now)
	check("正常")
	preview := func(name string) {
		if dir := os.Getenv("OLT_PREVIEW"); dir != "" {
			f, err := os.Create(filepath.Join(dir, name+".png"))
			must(t, err)
			must(t, png.Encode(f, v.Image()))
			must(t, f.Close())
		}
	}
	preview("gateway")
	v.SetDark(true)
	for range 3 {
		m.gatewayResult(Result{Reason: "timeout"}, now)
	}
	check("中断")
	if _, ok := v.Find("运行中"); !ok {
		t.Fatal("网关中断时监控仍应运行")
	}
	preview("gateway-dark")
	m.toggleMonitoring()
	check("未检测")
	must(t, m.configure(defaults()))
	a.snap.Set(m.snapshot(true))
	v.Frame()
	if _, ok := v.Find("网关状态"); ok {
		t.Fatal("清空网关应隐藏状态")
	}
}

func TestSettingsFooter(t *testing.T) {
	m := testMonitor(t)
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(6)
	v := ui.NewTester(a.view, 1100, 620)
	defer v.Close()
	v.Frame()
	v.Scroll(ui.Point{X: 600, Y: 400}, 0, 500)
	v.Advance(300 * time.Millisecond)
	must(t, v.Click("StevenModin"))
	must(t, v.Click("GitHub ↗"))
	urls := v.OpenedURLs()
	if len(urls) != 2 || urls[0] != "https://github.com/StevenModin" || urls[1] != "https://github.com/StevenModin/NetPulse" {
		t.Fatalf("设置页脚链接错误 %v", urls)
	}
}

func TestGatewayBadge(t *testing.T) {
	m := testMonitor(t)
	m.probeFn = func(string, int) Result { return Result{RTT: 2 * time.Millisecond} }
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(6)
	v := ui.NewTester(a.view, 1200, 780)
	defer v.Close()
	v.Frame()
	must(t, v.Click("接入网关"))
	v.Type("192.0.2.1")
	v.Frame()
	must(t, v.Click("测试连通性"))
	const label = "192.0.2.1 可达 · 2.0 ms"
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		v.Frame()
		if _, ok := v.Find(label); ok {
			break
		}
		time.Sleep(time.Millisecond)
	}
	for _, dark := range []bool{false, true} {
		v.SetDark(dark)
		v.Advance(200 * time.Millisecond)
		badge, ok := v.Find(label)
		button, _ := v.Find("测试连通性")
		rightGap := button.X + button.W - badge.X - badge.W
		if !ok || rightGap < 8 || rightGap > 12 || badge.Center().Y >= button.Y || button.Y-badge.Center().Y > 30 {
			t.Fatalf("测试结果应位于按钮正上方 %v %v", button, badge)
		}
		img := v.Image()
		start, _ := v.Find("启动")
		if img.RGBAAt(int(badge.Center().X), int(badge.Center().Y)-12) != img.RGBAAt(int(start.X)+12, int(start.Center().Y)) {
			t.Fatal("结果背景未与启动按钮一致")
		}
		if dir := os.Getenv("OLT_PREVIEW"); dir != "" {
			name := "settings.png"
			if dark {
				name = "settings-dark.png"
			}
			file, err := os.Create(filepath.Join(dir, name))
			must(t, err)
			must(t, png.Encode(file, img))
			must(t, file.Close())
		}
	}
	must(t, v.Click("接入网关"))
	v.Type("2")
	v.Frame()
	if _, ok := v.Find(label); ok {
		t.Fatal("修改地址后仍显示过期结果")
	}
}
