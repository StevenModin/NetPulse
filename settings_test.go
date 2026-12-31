package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestWorkerSetting(t *testing.T) {
	c := defaults()
	if c.Window != 10 || c.workerText() != "4*cpu" || c.workerLimit() != min(256, 4*runtime.NumCPU()) {
		t.Fatal(c)
	}
	for _, v := range []string{"", "cpu", "0*cpu", "1.5*cpu", "-1", "257", "4cpu", "2*cpu*cpu"} {
		if c.setWorkers(v) == nil {
			t.Fatal(v)
		}
	}
	must(t, c.setWorkers(" 256 *CPU "))
	if c.workerLimit() != 256 {
		t.Fatal(c)
	}
	must(t, c.setWorkers("12"))
	if c.workerLimit() != 12 || c.workerText() != "12" {
		t.Fatal(c)
	}
}

func TestWebhookSettings(t *testing.T) {
	m := testMonitor(t)
	_, err := m.db.Exec(`INSERT OR REPLACE INTO settings VALUES(1,'{"Workers":32,"Window":3,"Hooks":"https://a.test,https://b.test","WeCom":"https://c.test"}')`)
	must(t, err)
	must(t, m.load())
	c := m.config()
	if c.workerText() != "32" || c.Window != 3 || len(c.channels()) != 4 || c.deliveryChannels()[channelKey("true", "https://c.test")].URL != "https://c.test" {
		t.Fatal(c)
	}
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(6)
	v := ui.NewTester(a.view, 1200, 1000)
	defer v.Close()
	v.Frame()
	click := func(label string) { t.Helper(); must(t, v.Click(label)); v.Frame() }
	click("最大并发")
	v.Key(ui.Cmd, ui.KeyA)
	v.Type("2*cpu")
	click("Webhook 1 启用")
	click("删除 Webhook 2")
	click("添加 Webhook")
	click("Webhook 3 地址")
	v.Type("https://d.test")
	click("Webhook 3 签名密钥")
	v.Type("test-key")
	click("保存并应用")
	must(t, m.load())
	c = m.config()
	if c.workerText() != "2*cpu" || len(c.Webhooks) != 3 || c.Webhooks[0].Enabled || c.Webhooks[1].URL != "https://c.test" || c.Webhooks[2] != (endpoint{URL: "https://d.test", Secret: "test-key", Enabled: true}) || len(c.channels()) != 3 {
		t.Fatalf("设置未保存 %+v %s", c, a.message.Peek())
	}
	c.Webhooks = append(c.Webhooks, c.Webhooks[0])
	if c.valid() == nil {
		t.Fatal("允许重复地址")
	}
}

func TestWebhookTestButton(t *testing.T) {
	requests := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		ts := r.Header.Get("X-Webhook-Timestamp")
		if err != nil || r.Method != "POST" || ts == "" || r.Header.Get("X-Webhook-Signature") != signature("test-key", ts+"."+string(raw)) {
			t.Error("测试消息没有使用表单中的签名密钥")
		}
		requests <- string(raw)
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"errcode":0}`)
	}))
	defer srv.Close()
	m := testMonitor(t)
	a := &Desktop{m: m, snap: ui.NewSignal(m.snapshot(true))}
	a.page.Set(6)
	v := ui.NewTester(a.view, 1100, 1000)
	defer v.Close()
	v.Frame()
	click := func(label string) { t.Helper(); must(t, v.Click(label)); v.Frame() }
	wait := func(text string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			v.Frame()
			if _, ok := v.Find(text); ok {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("未显示", text)
	}
	checkColor := func(text string, success bool) {
		t.Helper()
		for _, dark := range []bool{false, true} {
			v.SetDark(dark)
			v.Advance(200 * time.Millisecond)
			rect, ok := v.Find(text)
			if !ok {
				t.Fatal(text)
			}
			img := v.Image()
			pixels := 0
			for y := int(rect.Y); y < int(rect.Y+rect.H); y++ {
				for x := int(rect.X); x < int(rect.X+rect.W); x++ {
					c := img.RGBAAt(x, y)
					diff := int(c.G) - int(c.R)
					if success && diff > 45 || !success && diff < -45 {
						pixels++
					}
				}
			}
			if pixels < 10 {
				t.Fatalf("测试结果颜色不符 %s dark=%v", text, dark)
			}
		}
	}
	click("添加 Webhook")
	click("测试 Webhook 1")
	wait("请输入有效的 HTTP 或 HTTPS 地址")
	click("Webhook 1 启用")
	click("Webhook 1 地址")
	v.Type(srv.URL)
	click("Webhook 1 签名密钥")
	v.Type("test-key")
	click("测试 Webhook 1")
	wait("测试消息已发送")
	checkColor("测试消息已发送", true)
	result, _ := v.Find("测试消息已发送")
	button, _ := v.Find("测试 Webhook 1")
	remove, ok := v.Find("删除 Webhook 1")
	if !ok || button.W != remove.W || button.H != remove.H || button.Y != remove.Y {
		t.Fatalf("测试和删除按钮应等大且对齐 %v %v", button, remove)
	}
	if result.Y < button.Y+button.H {
		t.Fatalf("测试结果应位于输入行下方 %v %v", button, result)
	}
	if len(requests) != 1 || len(m.config().Webhooks) != 0 {
		t.Fatal("测试应只发送一次且不保存配置")
	}
	raw := <-requests
	if !strings.Contains(raw, "Webhook 测试") || strings.Contains(raw, "@all") {
		t.Fatal(raw)
	}
	click("Webhook 1 地址")
	v.Key(ui.Cmd, ui.KeyA)
	v.Type(srv.URL + "/bad")
	click("测试 Webhook 1")
	wait("测试失败 · HTTP 403")
	checkColor("测试失败 · HTTP 403", false)
	if len(requests) != 1 {
		t.Fatal("失败不应重试")
	}
}

func TestWebhookReply(t *testing.T) {
	for _, tc := range []struct {
		host, body string
		ok         bool
	}{
		{"open.feishu.cn", `{"code":19021}`, false},
		{"open.feishu.cn", `{"StatusCode":0}`, true},
		{"oapi.dingtalk.com", `{"errcode":310000}`, false},
		{"oapi.dingtalk.com", `{"errcode":0}`, true},
		{"oapi.dingtalk.com", "", false},
		{"custom.test", "", true},
		{"custom.test", `{"errcode":40001}`, false},
	} {
		if err := checkWebhookReply(tc.host, strings.NewReader(tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.host, tc.body, err)
		}
	}
}

func TestSignedRequests(t *testing.T) {
	for _, host := range []string{"oapi.dingtalk.com", "open.feishu.cn", "custom.test"} {
		d := endpoint{URL: "https://" + host + "/robot?access_token=demo", Secret: "SECtest", Enabled: true}
		req, err := d.request(t.Context(), "测试", true, time.UnixMilli(1700000000123))
		must(t, err)
		raw, err := io.ReadAll(req.Body)
		must(t, err)
		var msg map[string]any
		must(t, json.Unmarshal(raw, &msg))
		if strings.Contains(req.URL.String()+string(raw), "SECtest") {
			t.Fatal("密钥泄漏")
		}
		q := req.URL.Query()
		switch host {
		case "oapi.dingtalk.com":
			if q.Get("access_token") != "demo" || q.Get("timestamp") != "1700000000123" || q.Get("sign") != "lrMq5E54T40t3FfGVjxdvoqIbXlWY6mzkZYiVoI6emk=" || msg["msgtype"] != "text" || msg["at"].(map[string]any)["isAtAll"] != true {
				t.Fatal(host)
			}
		case "open.feishu.cn":
			if msg["timestamp"] != "1700000000" || msg["sign"] != "G7XpBpG8NgG02fJOAhX6FRAObIljmFoxVReo8I62pEk=" || msg["msg_type"] != "text" || !strings.Contains(msg["content"].(map[string]any)["text"].(string), "user_id") {
				t.Fatal(host)
			}
		default:
			if req.Header.Get("X-Webhook-Timestamp") != "1700000000" || req.Header.Get("X-Webhook-Signature") != signature(d.Secret, "1700000000."+string(raw)) || msg["type"] != "text" {
				t.Fatal(host)
			}
		}
	}
}
