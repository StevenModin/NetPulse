package main

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug, "info": slog.LevelInfo, "warning": slog.LevelWarn, "error": slog.LevelError,
}

func logEvent(kind, ip, detail string) {
	level := slog.LevelInfo
	switch kind {
	case retry, "RECHECK_FAILED":
		level = slog.LevelWarn
	case outage, gatewayDown:
		level = slog.LevelError
	}
	slog.Log(context.Background(), level, labels[kind], "ip", ip, "detail", detail)
}

var logFilters = []mygo.FileFilter{{Name: "日志", Extensions: []string{"log"}}}

func (a *Desktop) exportLogs() {
	a.exportHistory("NetPulse-"+time.Now().Format("2006-01-02")+".log", "运行日志已导出", logFilters, exportRuntime)
}

// WAL 模式下，导出通过独立只读连接取得快照，不占用监控的写连接。
func readForExport(dbPath, path string, write func(*sql.DB, string) error) error {
	uri := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(dbPath), "/"), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	return write(db, path)
}

// 与事件历史共用数据库，运行日志按独立的保留周期清理。
// 仅在事务结束后记录日志，避免等待当前事务持有的唯一连接。
type runtimeLog struct{ db *sql.DB }

func (l runtimeLog) Write(p []byte) (int, error) {
	if _, err := l.db.Exec("INSERT INTO runtime_logs(at,line) VALUES(?,?)", time.Now().Unix(), string(p)); err != nil {
		// 数据库故障时不能再通过同一个日志器报告错误。
		fmt.Fprintf(os.Stderr, "写入运行日志失败 %v · %s", err, p)
		return 0, err
	}
	return len(p), nil
}

func exportRuntime(db *sql.DB, path string) error {
	rows, err := db.Query("SELECT line FROM runtime_logs ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	return writeExport(path, func(out *os.File) error {
		w := bufio.NewWriter(out)
		empty := true
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			if _, err := w.WriteString(line); err != nil {
				return err
			}
			empty = false
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if empty {
			return fmt.Errorf("暂无可导出的运行日志")
		}
		return w.Flush()
	})
}

// 导出中断时保留目标文件原有内容。
func writeExport(path string, write func(*os.File) error) error {
	out, err := os.CreateTemp(filepath.Dir(path), ".netpulse-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if err := write(out); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(out.Name(), path)
}

func (m *Monitor) maintain(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	last := ""
	for {
		m.checkpoint()
		now := time.Now()
		c := m.config()
		if e := m.reportAt(now, c); e != nil {
			slog.Error(e.Error())
		}
		day := now.Format("2006-01-02")
		if day != last {
			if e := cleanup(m.db, c, now); e != nil {
				slog.Error(e.Error())
			}
			last = day
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
