package main

import (
	"context"
	_ "embed"
	"fmt"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const appName = "NetPulse"

//go:embed icon.png
var appIcon []byte

//go:embed tray.png
var trayIcon []byte

func main() {
	mygo.App.SetName(appName)
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	dir, e := os.UserConfigDir()
	if e != nil {
		log.Fatal(e)
	}
	dir = filepath.Join(dir, "OLTScan")
	if e = os.MkdirAll(dir, 0700); e != nil {
		log.Fatal(e)
	}
	dbPath := filepath.Join(dir, "oltscan.db")
	db, e := openDB(dbPath)
	if e != nil {
		log.Fatal(e)
	}
	defer db.Close()
	m := &Monitor{db: db, nodes: map[string]*target{}}
	m.level.Set(slog.LevelWarn)
	slog.SetDefault(slog.New(slog.NewTextHandler(runtimeLog{db}, &slog.HandlerOptions{Level: &m.level})))
	slog.SetLogLoggerLevel(slog.LevelError)
	if e = m.load(); e != nil {
		log.Fatal(e)
	}
	if source, err := loadTheme(db); err != nil {
		slog.Warn("读取主题失败，跟随系统", "error", err)
	} else if source != mygo.ThemeSystem {
		mygo.Theme.SetSource(source)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	mygo.App.WhenReady(func() {
		a := &Desktop{dbPath: dbPath, background: &wg, m: m, snap: ui.NewSignal(m.snapshot(true)), setTheme: mygo.Theme.SetSource}
		w := mygo.NewWindow(mygo.WindowOptions{Title: appName, Width: 1200, Height: 780, MinWidth: 1100, MinHeight: 620, Content: ui.View(a.view)})
		if err := w.SetIcon(appIcon); err != nil {
			slog.Warn("设置窗口图标失败", "error", err)
		}
		focus := func() { w.Show(); w.Focus() }
		mygo.App.OnSecondInstance(func([]string, string) { focus() })
		tray, err := mygo.NewTray(mygo.TrayOptions{Icon: trayIcon, ToolTip: appName, Menu: mygo.NewMenu([]*mygo.MenuItem{
			{Label: "打开监控", Click: func(*mygo.MenuItem, *mygo.Window) { focus() }},
			{Label: "退出", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
		})})
		if err != nil {
			slog.Error(err.Error())
			a.message.Set("托盘创建失败，关闭窗口将退出程序")
		} else {
			w.OnClose(func(e *mygo.CloseEvent) {
				if !e.Quitting {
					e.PreventDefault()
					w.Hide()
				}
			})
		}
		visible := true
		w.OnHide(func() { visible = false })
		w.OnShow(func() { visible = true; a.snap.Set(m.snapshot(true)) })
		wg.Go(func() { m.run(ctx) })
		wg.Go(func() { m.maintain(ctx) })
		wg.Go(func() {
			m.dispatch(ctx, func(title, body string) error {
				var err error
				mygo.RunOnMain(func() {
					n := mygo.NewNotification(mygo.NotificationOptions{Title: title, Body: body})
					n.OnClick(focus)
					err = n.Show()
				})
				return err
			})
		})
		wg.Go(func() {
			tick := time.NewTicker(500 * time.Millisecond)
			defer tick.Stop()
			last := ""
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					mygo.RunOnMain(func() {
						snap := m.capture(false, visible)
						if snap == nil {
							return
						}
						if visible {
							a.snap.Set(snap)
						}
						c := snap.Counts
						tip := fmt.Sprintf("%s · %d 断网 · %d 复检 · %d 重试", appName, c[2], c[3], c[1])
						if snap.Status != "运行中" {
							tip = appName + " · " + snap.Status
						}
						if tray != nil && tip != last {
							tray.SetToolTip(tip)
							last = tip
						}
					})
				}
			}
		})
	})
	if err := mygo.App.Run(); err != nil {
		slog.Error(err.Error())
	}
	cancel()
	wg.Wait()
	m.checkpoint()
}
