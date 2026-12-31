package main

import (
	"bytes"
	"container/heap"
	"encoding/csv"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimeLevels(t *testing.T) {
	m := testMonitor(t)
	var out bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: &m.level})))
	must(t, m.change("", []Node{{IP: "::1", Enabled: true}}))
	probeResult := func(reason string) { m.complete(heap.Pop(&m.queue).(*target), Result{Reason: reason}, time.Now()) }
	probeResult("")
	if out.Len() != 0 {
		t.Fatal(out.String())
	}
	probeResult("timeout")
	probeResult("timeout")
	if strings.Count(out.String(), "level=WARN") != 1 || !strings.Contains(out.String(), "timeout") {
		t.Fatal(out.String())
	}
	c := m.config()
	c.LogLevel = "error"
	must(t, m.configure(c))
	out.Reset()
	for range m.policy(m.nodes["::1"].Node).Failures {
		probeResult("timeout")
	}
	if strings.Count(out.String(), "level=ERROR") != 1 {
		t.Fatal(out.String())
	}
	c.LogLevel = "info"
	must(t, m.configure(c))
	probeResult("")
	if !strings.Contains(out.String(), "level=INFO") {
		t.Fatal(out.String())
	}
	c.LogLevel = "debug"
	must(t, m.configure(c))
	probeResult("")
	if !strings.Contains(out.String(), "level=DEBUG") {
		t.Fatal(out.String())
	}
	reloaded := &Monitor{db: m.db, nodes: map[string]*target{}}
	must(t, reloaded.load())
	if reloaded.level.Level() != slog.LevelDebug {
		t.Fatal("未恢复日志等级")
	}
}

func TestExportRuntime(t *testing.T) {
	m := testMonitor(t)
	path := filepath.Join(t.TempDir(), "export.log")
	if exportRuntime(m.db, path) == nil {
		t.Fatal("无日志应提示")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("不应生成空日志文件")
	}
	now := time.Now()
	_, err := m.db.Exec("INSERT INTO runtime_logs(at,line) VALUES(?,?)", now.AddDate(0, 0, -m.cfg.LogDays-1).Unix(), "expired\n")
	must(t, err)
	writer := runtimeLog{m.db}
	for _, line := range []string{"first\n", "second\n"} {
		_, err = writer.Write([]byte(line))
		must(t, err)
	}
	must(t, cleanup(m.db, m.cfg, now))
	var seq int
	var schema, dbPath string
	must(t, m.db.QueryRow("PRAGMA database_list").Scan(&seq, &schema, &dbPath))
	must(t, readForExport(dbPath, path, exportRuntime))
	b, err := os.ReadFile(path)
	must(t, err)
	if string(b) != "first\nsecond\n" {
		t.Fatal(string(b))
	}
}

func TestExportFilteredEvents(t *testing.T) {
	m := testMonitor(t)
	for i := range logPageSize + 2 {
		ev := Event{At: time.Unix(int64(i), 0), Name: "=node", Detail: "a,b", Kind: retry}
		_, err := m.db.Exec("INSERT INTO events(kind,at,data) VALUES(?,?,?)", ev.Kind, i, encode(ev))
		must(t, err)
	}
	path := filepath.Join(t.TempDir(), "events.csv")
	must(t, exportEvents(path, m.db, retry, "node", 1, 1000, "csv"))
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	must(t, err)
	if len(rows) != logPageSize+2 || rows[1][2] != "'=node" || rows[1][6] != "a,b" {
		t.Fatal(len(rows))
	}
	logPath := filepath.Join(t.TempDir(), "events.log")
	must(t, exportEvents(logPath, m.db, retry, "node", 1, 1000, "log"))
	content, err := os.ReadFile(logPath)
	must(t, err)
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) != len(rows)-1 || !strings.HasPrefix(lines[0], rows[1][0]+" ["+labels[retry]+"]") ||
		!strings.Contains(lines[0], `节点="=node"`) || !strings.Contains(lines[0], `详情="a,b"`) {
		t.Fatal(lines[0])
	}
}
