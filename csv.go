package main

import (
	"bufio"
	"bytes"
	"database/sql"
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

//go:embed nodes.example.csv
var nodeTemplate []byte

func saveNodeTemplate(path string) error {
	return os.WriteFile(path, nodeTemplate, 0o644)
}

func readCSV(r io.Reader) ([]Node, error) {
	data, e := io.ReadAll(r)
	if e != nil {
		return nil, e
	}
	// WPS 重新保存后可能改用 GBK。按整份文件判断，避免同一文件按多种编码解读。
	if utf8.Valid(data) {
		data = bytes.TrimPrefix(data, []byte("\ufeff"))
	} else {
		if bytes.HasPrefix(data, []byte("\ufeff")) {
			return nil, fmt.Errorf("CSV 带有 UTF-8 BOM，但内容不是有效的 UTF-8")
		}
		data, e = simplifiedchinese.GBK.NewDecoder().Bytes(data)
		if e != nil || bytes.ContainsRune(data, utf8.RuneError) {
			return nil, fmt.Errorf("CSV 编码无效，请使用 UTF-8 或 GBK")
		}
	}
	reader := csv.NewReader(bytes.NewReader(data))
	header, e := reader.Read()
	if e != nil {
		return nil, e
	}
	col := map[string]int{}
	for i, k := range header {
		k = strings.ToLower(strings.TrimSpace(k))
		// 兼容旧版导出，同一字段的新旧列同时出现时按重复列处理。
		switch k {
		case "ip":
			k = "host"
		case "name":
			k = "device_name"
		}
		if _, ok := col[k]; ok {
			return nil, fmt.Errorf("重复列 %s", k)
		}
		col[k] = i
	}
	if _, ok := col["host"]; !ok {
		return nil, fmt.Errorf("首行需要 host 列")
	}
	var ns []Node
	for {
		row, e := reader.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		line, _ := reader.FieldPos(0)
		get := func(key string) string {
			if i, ok := col[key]; ok {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		n := Node{IP: get("host"), Name: get("device_name"), Port: get("emergency_interface"), Enabled: true}
		if e = n.normalize(); e != nil {
			return nil, fmt.Errorf("第 %d 行 · %w", line, e)
		}
		ns = append(ns, n)
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("CSV 无节点")
	}
	return ns, nil
}
func exportCSV(path string, rows []Row) error {
	f, e := os.Create(path)
	if e != nil {
		return e
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.UseCRLF = true
	if e = w.Write([]string{"\ufeffhost", "device_name", "emergency_interface"}); e != nil {
		return e
	}
	for _, r := range rows {
		if e = w.Write([]string{r.IP, r.Name, r.Port}); e != nil {
			return e
		}
	}
	w.Flush()
	return w.Error()
}

func exportEvents(path string, db *sql.DB, kind, q string, from, to int64, format string) error {
	filter, args := eventFilter(kind, q, from, to)
	rows, err := db.Query("SELECT data"+filter+" ORDER BY at DESC,id DESC", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	return writeExport(path, func(f *os.File) error {
		out := bufio.NewWriter(f)
		w := csv.NewWriter(out)
		switch format {
		case "csv":
			w.UseCRLF = true
			if err = w.Write([]string{"\ufeff发生时间", "事件类型", "节点名称", "IP 地址", "开始时间", "持续时长", "详情"}); err != nil {
				return err
			}
		case "log":
		default:
			return fmt.Errorf("不支持的日志格式 %q", format)
		}
		for rows.Next() {
			var raw []byte
			var ev Event
			if err = rows.Scan(&raw); err != nil {
				return err
			}
			if err = json.Unmarshal(raw, &ev); err != nil {
				return err
			}
			at, start := ev.At.Local().Format(stamp), ev.Start.Local().Format(stamp)
			duration := ev.Duration.Round(time.Second).String()
			if format == "log" {
				if _, err := fmt.Fprintf(out, "%s [%s] 节点=%q IP=%s 开始=%s 持续=%s 详情=%q\n", at, labels[ev.Kind], ev.Name, ev.IP, start, duration, ev.Detail); err != nil {
					return err
				}
				continue
			}
			record := []string{at, labels[ev.Kind], ev.Name, ev.IP, start, duration, ev.Detail}
			for i, v := range record {
				if v != "" && strings.ContainsRune("=+-@\t\r\n", rune(v[0])) {
					record[i] = "'" + v
				}
			}
			if err = w.Write(record); err != nil {
				return err
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		return out.Flush()
	})
}
