package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

type rotatingLog struct{ dir string }

func (l rotatingLog) Write(p []byte) (int, error) {
	path := filepath.Join(l.dir, "runtime-"+time.Now().Format("2006-01-02")+".log")
	if info, e := os.Stat(path); e == nil && info.Size() >= 2<<20 {
		for i := 2; i >= 1; i-- {
			src := path
			if i > 1 {
				src += ".1"
			}
			if err := os.Rename(src, fmt.Sprintf("%s.%d", path, i)); err != nil && !os.IsNotExist(err) {
				return 0, err
			}
		}
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return 0, e
	}
	defer f.Close()
	return f.Write(p)
}
func (m *Monitor) maintain(ctx context.Context, dir string) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	last := ""
	for {
		m.checkpoint()
		now := time.Now()
		c := m.config()
		if e := m.reportAt(now, c); e != nil {
			log.Print(e)
		}
		day := now.Format("2006-01-02")
		if day != last {
			if e := cleanup(m.db, c, now); e != nil {
				log.Print(e)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "runtime-*.log*"))
			for _, f := range files {
				if info, e := os.Stat(f); e == nil && info.ModTime().Before(now.AddDate(0, 0, -c.LogDays)) {
					if e = os.Remove(f); e != nil {
						log.Print(e)
					}
				}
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
