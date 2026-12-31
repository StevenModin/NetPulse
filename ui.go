package main

import (
	"database/sql"
	"fmt"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Desktop struct {
	dbPath        string
	background    *sync.WaitGroup
	setTheme      func(mygo.ThemeSource)
	m             *Monitor
	snap          *ui.Signal[*Snapshot]
	page          ui.Signal[int]
	message       ui.Signal[string]
	editing       Node
	tables        [4]*ui.Signal[ui.TableLayout]
	editingPolicy SavedPolicy
}

var (
	sidebarLogo = func() *ui.Bitmap {
		logo, err := ui.DecodeBitmap(appIcon)
		if err != nil {
			panic(err)
		}
		return logo
	}()
	fill            = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	bar             = s.Of(s.Align(s.Center), s.Gap(10))
	canvas          = s.LightDark(s.Hex("#f5f7fa"), s.Hex("#121419"))
	surface         = s.LightDark(s.Hex("#ffffff"), s.Hex("#1c2027"))
	outline         = s.LightDark(s.Hex("#e2e8f0"), s.Hex("#343b46"))
	violet          = s.LightDark(s.Hex("#6545cf"), s.Hex("#7554d9"))
	violetText      = s.LightDark(s.Hex("#6545cf"), s.Hex("#b7a4ff"))
	muted           = s.TextColor(s.Palette.TextMuted)
	paper           = s.Of(s.Background(surface), s.BorderWidth(1), s.BorderColor(outline), s.Radius(8), s.Padding(14), s.Gap(10))
	titleStyle      = s.Of(s.FontSize(17), s.FontWeight(s.Bold))
	startText       = s.LightDark(s.Hex("#235540"), s.Hex("#c3e7d4"))
	startBackground = s.LightDark(s.Hex("#dfede5"), s.Hex("#294139"))
	startStyle      = s.Of(
		s.TextColor(startText),
		s.Background(startBackground),
		s.Hover(s.Background(s.LightDark(s.Hex("#d1e4d9"), s.Hex("#324e43")))),
		s.Pressed(s.Background(s.LightDark(s.Hex("#c3dacd"), s.Hex("#39594c")))),
	)
	pauseText       = s.LightDark(s.Hex("#843e45"), s.Hex("#f4cbd0"))
	pauseBackground = s.LightDark(s.Hex("#f5e4e5"), s.Hex("#493236"))
	pauseStyle      = s.Of(
		s.TextColor(pauseText),
		s.Background(pauseBackground),
		s.Hover(s.Background(s.LightDark(s.Hex("#eed7d9"), s.Hex("#573d42")))),
		s.Pressed(s.Background(s.LightDark(s.Hex("#e8cbce"), s.Hex("#63464b")))),
	)
	warningText = s.LightDark(s.Hex("#b45309"), s.Hex("#fbbf24"))
	colors      = [...]s.Color{
		s.LightDark(s.Hex("#047857"), s.Hex("#6ee7b7")),
		s.LightDark(s.Hex("#ad9000"), s.Hex("#ffeb3b")),
		s.LightDark(s.Hex("#dc2626"), s.Hex("#fca5a5")),
		s.LightDark(s.Hex("#2563eb"), s.Hex("#93c5fd")),
	}
)

func spacer()          { ui.Column().Style(s.Grow(1)) }
func heading(v string) { ui.Text(v).Style(titleStyle) }
func (a *Desktop) feedback(e error, msg string) {
	if e != nil {
		a.message.Set(e.Error())
		return
	}
	a.message.Set(msg)
	a.snap.Set(a.m.snapshot(true))
}
func (a *Desktop) nav(i int) { a.message.Set(""); a.page.Set(i) }
func (a *Desktop) view() {
	for i := range a.tables {
		if a.tables[i] == nil {
			a.tables[i] = ui.NewSignalFunc(ui.TableLayout{}, ui.TableLayout.Equal)
		}
	}
	ctx := ui.Current()
	ui.Effect(func() {
		prefs := ctx.Preferences()
		themed := func(base *ui.Theme) *ui.Theme {
			prefs.Accent = base.Resolve(violet)
			theme := base.WithPreferences(prefs)
			// 窗口失焦时仍保留选中项和开关的紫色标记。
			theme.InactiveAccent = theme.Accent
			return theme
		}
		ctx.SetThemes(themed(ui.LightTheme()), themed(ui.DarkTheme()))
	})
	ui.Row().Style(fill, s.Background(canvas), s.FontSize(13)).Children(func() {
		ui.Column().Style(s.Width(174), s.Height(s.Fill), s.Background(surface), s.Padding(15), s.Gap(12)).Children(func() {
			ui.Row().Style(bar, s.PaddingTop(4), s.PaddingBottom(12)).Children(func() {
				ui.Image(sidebarLogo).Style(s.Width(40), s.Height(40))
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Text(appName).Style(s.TextColor(violetText), s.FontWeight(s.Bold), s.FontSize(20))
					ui.Text("Ping Anything").Style(muted, s.FontSize(13))
				})
			})
			for _, item := range []struct {
				page int
				name string
			}{{0, "状态总览"}, {1, "节点管理"}, {2, "异常日志"}, {3, "策略管理"}, {6, "系统设置"}} {
				ui.DynamicOn(func() int { return a.page.Get() }, func(p int) {
					button := ui.Button[string]
					if p == item.page || p == 4 && item.page == 1 || p == 5 && item.page == 3 {
						button = ui.PrimaryButton[string]
					}
					button(item.name).OnClick(func() { a.nav(item.page) }).Style(s.Width(s.Fill))
				})
			}
			spacer()
			ui.Row().Style(s.Width(s.Fill), s.Height(1), s.Background(outline))
			a.themeSwitch()
			ui.Row().Style(s.Width(s.Fill), s.Height(1), s.Background(outline))
			ui.DynamicOn(func() string { return a.snap.Get().GatewayStatus }, func(status string) {
				if status == "" {
					return
				}
				color := s.Palette.TextMuted
				switch status {
				case "正常":
					color = colors[0]
				case "中断":
					color = colors[2]
				case "检测中", "检测错误":
					color = warningText
				}
				sidebarStatus("网关状态", status, color)
			})
			ui.DynamicOn(func() bool { return a.snap.Get().Paused }, func(paused bool) {
				label, look := "暂停", pauseStyle
				if paused {
					label, look = "启动", startStyle
					sidebarStatus("监控状态", "已暂停", s.Palette.TextMuted)
				} else {
					sidebarStatus("监控状态", "运行中", colors[0])
				}
				ui.Button(label).Style(
					look, s.Width(s.Fill), s.Height(36), s.BorderWidth(0), s.FontWeight(s.Bold),
				).OnClick(func() {
					a.m.toggleMonitoring()
					a.snap.Set(a.m.snapshot(true))
				})
			})
		})
		ui.Column().Style(s.Grow(1), s.Height(s.Fill), s.Padding(20), s.Gap(14)).Children(func() {
			ui.DynamicOn(func() bool { return a.snap.Get().Banner != "" }, func(show bool) {
				if show {
					ui.Text(func() string { return a.snap.Get().Banner }).Style(s.TextColor(warningText), s.FontWeight(s.Bold))
				}
			})
			ui.DynamicOn(func() int { return a.page.Get() }, func(i int) {
				switch i {
				case 0, 1:
					a.overview(i == 1)
				case 2:
					a.logs()
				case 3:
					a.policyManager()
				case 4:
					a.editor()
				case 5:
					a.policyEditor()
				case 6:
					a.settings()
				}
			})
			ui.Text(&a.message).Style(s.TextColor(warningText))
		})
	})
}
func sidebarStatus(label, status string, color s.Color) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
		ui.Text(label)
		spacer()
		ui.Column().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(color))
		ui.Text(status).Style(s.TextColor(color), s.FontSize(12))
	})
}

func (a *Desktop) themeSwitch() {
	ctx := ui.Current()
	dark := ui.NewSignal(ctx.Theme().Dark)
	ui.Effect(func() { dark.Set(ctx.Theme().Dark) })
	ui.Row().Style(bar, s.Width(s.Fill)).Children(func() {
		ui.Text("暗色模式")
		spacer()
		ui.Themed(func() *ui.Theme {
			// 仅调整开关关闭时的轨道，避免影响其他控件的边框。
			t := *ctx.Theme()
			t.Border = s.Hex("#d7ccff")
			return &t
		}).Style(s.Background(surface)).Children(func() {
			ui.Switch(dark, "").Label("切换暗色模式").OnChange(func() {
				source := mygo.ThemeLight
				if dark.Peek() {
					source = mygo.ThemeDark
				}
				if err := saveTheme(a.m.db, source); err != nil {
					dark.Set(ctx.Theme().Dark)
					a.message.Set("主题保存失败：" + err.Error())
					return
				}
				a.setTheme(source)
			})
		})
	})
}

func (a *Desktop) edit(n Node) { a.editing = n; a.nav(4) }

var csvFilters = []mygo.FileFilter{{Name: "CSV", Extensions: []string{"csv"}}}

func (a *Desktop) saveCSV(name, message string, write func(string) error) {
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{DefaultPath: name, Filters: csvFilters})
	if err == nil && path == "" {
		return
	}
	if err == nil {
		err = write(path)
	}
	a.feedback(err, message)
}

func (a *Desktop) exportHistory(name, message string, filters []mygo.FileFilter, write func(*sql.DB, string) error) {
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{DefaultPath: name, Filters: filters})
	if err != nil {
		a.feedback(err, "")
		return
	}
	if path == "" {
		return
	}
	a.message.Set("正在导出日志…")
	a.background.Go(func() {
		err := readForExport(a.dbPath, path, write)
		mygo.RunOnMain(func() { a.feedback(err, message) })
	})
}

func (a *Desktop) importCSV() {
	paths, e := mygo.Dialog.Open(mygo.OpenDialogOptions{Filters: csvFilters})
	if e != nil {
		a.feedback(e, "")
		return
	}
	if len(paths) == 0 {
		return
	}
	f, e := os.Open(paths[0])
	if e != nil {
		a.feedback(e, "")
		return
	}
	defer f.Close()
	ns, e := readCSV(f)
	if e == nil {
		e = a.m.change("", ns)
	}
	a.feedback(e, fmt.Sprintf("已导入 %d 个节点，均已启用探测", len(ns)))
}
func rank(r Row) int {
	if !r.Enabled {
		return 5
	}
	switch r.Status {
	case down:
		return 0
	case checking:
		return 1
	case retry:
		return 2
	}
	if r.Error != "" {
		return 3
	}
	return 4
}
func cell(v string, w int) { ui.Text(v).Style(s.Width(w)) }
func (a *Desktop) overview(manage bool) {
	layout := a.tables[0]
	if manage {
		layout = a.tables[1]
	}
	columns := []ui.TableColumn{
		{Title: "状态", Width: 100, MinWidth: 80},
		{Title: "节点名称", MinWidth: 120},
		{Title: "IP 地址", Width: 165, MinWidth: 100},
	}
	if manage {
		columns = append(columns,
			ui.TableColumn{Title: "绑定策略", Width: 110, MinWidth: 80},
			ui.TableColumn{Title: "应急接口", Width: 140, MinWidth: 80})
	} else {
		columns = append(columns,
			ui.TableColumn{Title: "RTT / 失败", Width: 110, MinWidth: 80},
			ui.TableColumn{Title: "本次抖动", Width: 85, MinWidth: 70},
			ui.TableColumn{Title: "最近检测 / 中断时长", Width: 175, MinWidth: 100})
	}
	columns = append(columns, ui.TableColumn{Title: "操作", Width: 80, MinWidth: 76})
	if manage {
		columns = append([]ui.TableColumn{{ID: "select", Width: 44, MinWidth: 40}}, columns...)
	}
	search := ui.NewSignal("")
	status := ui.NewSignal(-1)
	rows := ui.NewMemoFunc(func() []Row {
		q := strings.ToLower(search.Get())
		filter := status.Get()
		var rows []Row
		for _, r := range a.snap.Get().Rows {
			if filter >= 0 && r.statusIndex() != filter {
				continue
			}
			if (manage || r.Enabled) && strings.Contains(strings.ToLower(r.Name+" "+r.IP), q) {
				rows = append(rows, r)
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			x, y := rows[i], rows[j]
			if !manage && rank(x) != rank(y) {
				return rank(x) < rank(y)
			}
			return x.IP < y.IP
		})
		return rows
	}, nil)
	selected := ui.NewSignalFunc(map[string]bool{}, nil)
	confirmDelete := ui.NewSignal(false)
	setSelection := func(picks map[string]bool) { confirmDelete.Set(false); selected.Set(picks) }
	clearSelection := func() { setSelection(map[string]bool{}) }
	ui.Row().Style(bar).Children(func() {
		if manage {
			heading("节点管理")
		} else {
			heading("状态总览")
		}
		ui.Text(func() string {
			if status.Get() >= 0 || search.Get() != "" {
				return fmt.Sprintf("匹配 %d 个节点", len(rows.Get()))
			}
			return fmt.Sprintf("共 %d 个节点", len(a.snap.Get().Rows))
		}).Style(muted)
		spacer()
		ui.TextInput(search).Placeholder("搜索名称或 IP").Label("搜索节点").Style(s.Width(190)).OnChange(clearSelection)
		if manage {
			ui.Button("生成模板").OnClick(func() {
				a.saveCSV("nodes.template.csv", "CSV 模板已保存，导入前请替换两行示例节点", saveNodeTemplate)
			})
			ui.Button("导入 CSV").OnClick(a.importCSV)
			ui.Button("导出 CSV").OnClick(func() {
				a.saveCSV("nodes.csv", "节点清单已导出", func(path string) error {
					return exportCSV(path, a.snap.Peek().Rows)
				})
			})
			ui.PrimaryButton("新增节点").OnClick(func() { a.edit(Node{Enabled: true}) })
		}
	})
	if !manage {
		ui.Row().Style(bar).Children(func() {
			for i, name := range []string{"正常在线", "正在重试", "确认断网", "恢复复检"} {
				active := func() bool { return status.Get() == i }
				ui.ButtonBase().Label(name).AccessSelected(active).OnClick(func() {
					if status.Peek() == i {
						status.Set(-1)
					} else {
						status.Set(i)
					}
				}).Style(paper, s.Grow(1), s.Direction(s.Vertical), s.Align(s.Start), s.Cursor(s.CursorPointer),
					s.Hover(s.BorderColor(colors[i])),
					s.BorderColor(func() s.Color {
						if active() {
							return colors[i]
						}
						return outline
					}),
					s.Background(func() s.Color {
						if active() {
							if i == 1 {
								return s.LightDark(s.Hex("#fff9cf"), s.Hex("#393519"))
							}
							return s.LightDark(s.Hex("#ede9fe"), s.Hex("#322954"))
						}
						return surface
					}),
				).Children(func() {
					ui.Text(name).Style(muted)
					ui.Text(func() string { return fmt.Sprint(a.snap.Get().Counts[i]) }).Style(s.FontSize(25), s.FontWeight(s.Bold), s.TextColor(colors[i]))
				})
			}
		})
	}
	ui.Column().Style(paper, s.Grow(1)).Children(func() {
		if manage {
			apply := func(enabled bool, action string) {
				count, err := a.m.setEnabled(selected.Peek(), enabled)
				if err != nil {
					a.message.Set(err.Error())
					return
				}
				clearSelection()
				if count == 0 {
					a.message.Set("所选节点的探测均已" + action)
					return
				}
				a.feedback(nil, fmt.Sprintf("已%s %d 个节点的探测", action, count))
			}
			empty := func() bool { return len(selected.Get()) == 0 }
			ui.Row().Style(bar).Children(func() {
				ui.Text(func() string {
					return fmt.Sprintf("已选 %d / %d 个节点", len(selected.Get()), len(rows.Get()))
				}).Style(s.TextColor(violetText))
				ui.Button("取消选择").Disabled(empty).OnClick(clearSelection)
				spacer()
				ui.PrimaryButton("启动探测").Disabled(empty).OnClick(func() { apply(true, "启动") })
				ui.Button("关闭探测").Disabled(empty).OnClick(func() { apply(false, "关闭") })
				ui.Button(func() string {
					if confirmDelete.Get() {
						return fmt.Sprintf("确认删除 %d 个节点", len(selected.Get()))
					}
					return "删除节点"
				}).Style(pauseStyle, s.BorderWidth(0)).Disabled(empty).OnClick(func() {
					if !confirmDelete.Peek() {
						confirmDelete.Set(true)
						return
					}
					picks := selected.Peek()
					confirmDelete.Set(false)
					if err := a.m.deleteNodes(picks); err != nil {
						a.feedback(err, "")
						return
					}
					clearSelection()
					a.feedback(nil, fmt.Sprintf("已删除 %d 个节点", len(picks)))
				})
			})
		}
		ui.Show(func() bool { return len(a.snap.Get().Rows) == 0 }, func() { ui.Text("暂无节点，请在节点管理中新增或导入 CSV。").Style(muted) })
		ui.Show(func() bool { return len(a.snap.Get().Rows) > 0 && len(rows.Get()) == 0 }, func() {
			ui.Text("没有符合当前条件的节点。").Style(muted)
		})
		ui.Table(rows.Get, func(r Row) string { return r.IP }, columns, func(r Row, col int) {
			if manage {
				if col == 0 {
					checked := ui.NewSignal(false)
					ui.Effect(func() { checked.Set(selected.Get()[r.IP]) })
					ui.Checkbox(checked, "").Label("选择 " + r.IP).OnChange(func() {
						picks := selected.Peek()
						if checked.Peek() {
							picks[r.IP] = true
						} else {
							delete(picks, r.IP)
						}
						setSelection(picks)
					})
					return
				}
				col--
			}
			switch col {
			case 0:
				label, color := labels[r.Status], colors[0]
				switch {
				case !r.Enabled:
					label, color = "已停用", s.Palette.TextMuted
				case r.Status == down:
					color = colors[2]
				case r.Status == checking:
					color = colors[3]
				case r.Status == retry:
					color = warningText
					if !manage {
						color = s.LightDark(s.Hex("#806b00"), s.Hex("#ffeb3b"))
					}
				case r.Error != "":
					label, color = "探测错误", colors[2]
				case r.Last.IsZero():
					label, color = "待探测", s.Palette.TextMuted
				}
				ui.Text(label).Style(s.TextColor(color))
			case 1:
				ui.Text(r.Name).Style(s.SingleLine(true))
			case 2:
				ui.Text(r.IP)
			default:
				if manage {
					switch col {
					case 3:
						ui.Text(r.PolicyName).Style(s.SingleLine(true))
					case 4:
						ui.Text(r.Port).Style(s.SingleLine(true))
					case 5:
						ui.Button("编辑").OnClick(func() { a.edit(r.Node) })
					}
					return
				}
				switch col {
				case 3:
					latency := "—"
					if !r.Last.IsZero() {
						latency = fmt.Sprintf("%.1f ms", float64(r.RTT)/1e6)
					}
					if r.Error != "" {
						latency = fmt.Sprintf("失败 %d 次", r.Fail)
					}
					ui.Text(latency)
				case 4:
					ui.Text(fmt.Sprint(r.Jitters))
				case 5:
					when := "—"
					if !r.Last.IsZero() {
						when = r.Last.Format("15:04:05")
						if r.offline() {
							when += " / " + max(0, r.Last.Sub(r.Since)-r.Excluded).Round(time.Second).String()
						}
					}
					ui.Text(when)
				case 6:
					ui.Button("编辑").OnClick(func() { a.edit(r.Node) })
				}
			}
		}).Columns(layout).RowHeight(42).Style(s.Grow(1), s.Width(s.Fill)).HeaderCell(func(_ ui.Element, col int) {
			if !manage || col != 0 {
				return
			}
			all := ui.NewSignal(ui.CheckOff)
			ui.Effect(func() {
				switch len(selected.Get()) {
				case 0:
					all.Set(ui.CheckOff)
				case len(rows.Get()):
					all.Set(ui.CheckOn)
				default:
					all.Set(ui.CheckMixed)
				}
			})
			ui.CheckboxState(all, "").Label("全选当前结果").
				Disabled(func() bool { return len(rows.Get()) == 0 }).OnChange(func() {
				picks := map[string]bool{}
				if all.Peek() == ui.CheckOn {
					for _, r := range rows.Get() {
						picks[r.IP] = true
					}
				}
				setSelection(picks)
			})
		})
	})
}
func (a *Desktop) logs() {
	q, from, to := ui.NewSignal(""), ui.NewSignal(""), ui.NewSignal("")
	kind := ui.NewSignal("")
	data := ui.NewSignalFunc(logPage{}, nil)
	var table *ui.TableElement[Event, string]
	target := ui.NewSignal("")
	bounds := func() (int64, int64, bool) {
		lo, hi := int64(0), int64(1<<62)
		for i, v := range []string{from.Peek(), to.Peek()} {
			if v != "" {
				d, e := time.ParseInLocation("2006-01-02", v, time.Local)
				if e != nil {
					a.message.Set("日期格式应为 YYYY-MM-DD")
					return 0, 0, false
				}
				if i == 0 {
					lo = d.Unix()
				} else {
					hi = d.AddDate(0, 0, 1).Unix()
				}
			}
		}
		return lo, hi, true
	}
	confirmClear := ui.NewSignal(false)
	load := func(filter string, page int) {
		confirmClear.Set(false)
		lo, hi, ok := bounds()
		if !ok {
			return
		}
		result, e := history(a.m.db, filter, q.Peek(), lo, hi, page)
		if e != nil {
			a.message.Set(e.Error())
			return
		}
		a.message.Set("")
		kind.Set(filter)
		data.Set(result)
		if result.Total > 0 {
			table.Rows.ScrollTo(0, s.Start)
		}
		target.Set("")
	}
	refresh := func() { load(kind.Peek(), 1) }
	export := func(format string, filters []mygo.FileFilter) {
		confirmClear.Set(false)
		lo, hi, ok := bounds()
		if !ok {
			return
		}
		filter, keyword := kind.Peek(), q.Peek()
		a.exportHistory("events."+format, "已导出符合筛选条件的全部事件", filters, func(db *sql.DB, path string) error {
			return exportEvents(path, db, filter, keyword, lo, hi, format)
		})
	}
	ui.Row().Style(bar).Children(func() {
		heading("异常与断网日志")
		spacer()
		ui.Button("导出 CSV").OnClick(func() { export("csv", csvFilters) })
		ui.Button("导出 LOG").OnClick(func() { export("log", logFilters) })
		ui.Button("清空日志").Style(pauseStyle, s.BorderWidth(0)).OnClick(func() { confirmClear.Set(true) })
	})
	ui.Show(confirmClear.Get, func() {
		ui.Row().Style(bar).Children(func() {
			ui.Text("将永久删除全部异常日志（含未筛选出的记录），影响报表断网统计。")
			spacer()
			ui.Button("取消").OnClick(func() { confirmClear.Set(false) })
			ui.Button("确认清空全部").Style(pauseStyle, s.BorderWidth(0)).OnClick(func() {
				confirmClear.Set(false)
				if _, err := a.m.db.Exec("DELETE FROM events"); err != nil {
					a.feedback(err, "")
					return
				}
				data.Set(logPage{})
				target.Set("")
				a.feedback(nil, "已清空全部异常日志")
			})
		})
	})
	jump := func() {
		n, err := strconv.Atoi(strings.TrimSpace(target.Peek()))
		if err != nil || n < 1 || n > data.Peek().Pages {
			a.message.Set(fmt.Sprintf("请输入 1 至 %d 之间的页码", data.Peek().Pages))
			return
		}
		load(kind.Peek(), n)
	}
	ui.Row().Style(bar).Children(func() {
		ui.DynamicOn(kind.Get, func(active string) {
			for _, k := range []string{"", jitter, outage, recovery, checking, retry, "RECHECK_FAILED", reminder, gatewayDown, gatewayUp} {
				label := labels[k]
				if k == "" {
					label = "全部"
				}
				button := ui.Button[string]
				if k == active {
					button = ui.PrimaryButton[string]
				}
				button(label).OnClick(func() { load(k, 1) })
			}
		})
	})
	ui.Row().Style(bar, s.Width(s.Fill)).Children(func() {
		ui.TextInput(q).OnSubmit(refresh).Label("关键词").Placeholder("搜索节点名称、IP 或详情").Style(s.Grow(1))
		ui.TextInput(from).OnSubmit(refresh).Label("开始日期").Placeholder("开始 YYYY-MM-DD").Style(s.Width(165))
		ui.Text("至").Style(muted)
		ui.TextInput(to).OnSubmit(refresh).Label("结束日期").Placeholder("结束 YYYY-MM-DD").Style(s.Width(165))
		ui.PrimaryButton("查询 / 刷新").OnClick(refresh)
	})
	columns := []ui.TableColumn{
		{Title: "发生时间", Width: 180, MinWidth: 100},
		{Title: "事件类型", Width: 110, MinWidth: 80},
		{Title: "节点名称", Width: 150, MinWidth: 100},
		{Title: "IP 地址", Width: 165, MinWidth: 100},
		{Title: "开始时间", Width: 180, MinWidth: 100},
		{Title: "持续时长", Width: 100, MinWidth: 80},
		{Title: "详情", MinWidth: 200},
	}
	table = ui.Table(func() []Event { return data.Get().Rows }, func(e Event) string { return e.IP + e.At.String() + e.Kind }, columns, func(e Event, col int) {
		switch col {
		case 0:
			ui.Text(e.At.Local().Format(stamp))
		case 1:
			ui.Text(labels[e.Kind])
		case 2:
			ui.Text(e.Name).Style(s.SingleLine(true))
		case 3:
			ui.Text(e.IP)
		case 4:
			ui.Text(e.Start.Local().Format(stamp))
		case 5:
			ui.Text(e.Duration.Round(time.Second).String())
		case 6:
			ui.Text(e.Detail).Style(s.SingleLine(true))
		}
	}).Columns(a.tables[2]).RowHeight(42).Style(s.Grow(1), s.Width(s.Fill))
	ui.Row().Style(bar, s.Width(s.Fill)).Children(func() {
		ui.Text(func() string {
			return fmt.Sprintf("共 %d 条  ·  每页 %d 条", data.Get().Total, logPageSize)
		}).Style(muted)
		spacer()
		ui.Button("上一页").Disabled(func() bool { return data.Get().Number <= 1 }).OnClick(func() { load(kind.Peek(), data.Peek().Number-1) })
		ui.Text(func() string {
			p := data.Get()
			if p.Total == 0 {
				return "暂无记录"
			}
			return fmt.Sprintf("第 %d / %d 页", p.Number, p.Pages)
		}).Style(s.FontWeight(s.Bold))
		ui.Button("下一页").Disabled(func() bool { p := data.Get(); return p.Number >= p.Pages }).OnClick(func() { load(kind.Peek(), data.Peek().Number+1) })
		ui.Column().Style(s.Width(1), s.Height(20), s.Background(outline))
		single := func() bool { return data.Get().Pages < 2 }
		ui.TextInput(target).OnSubmit(jump).Label("跳转页码").Placeholder("页码").Disabled(single).Style(s.Width(72))
		ui.PrimaryButton("跳转").Disabled(single).OnClick(jump)
	})
	refresh()
}
