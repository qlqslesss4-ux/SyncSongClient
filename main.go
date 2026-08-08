package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

const (
	configFileName       = "config.json"
	httpTimeout          = 5 * time.Second // 单个 HTTP 请求超时
	maxPages             = 100             // 分页安全上限，防止接口异常时无限翻页
	pageSize             = 20
	firstRunPageSize     = 100
	songPath             = "/api/song"
	legacySongPath       = "/api/song/group/song"
	externalAPIKeyPath   = "a3f7b2c14d5e6f7a8b9c0d1e2f3a4b5c"
	targetAPIPath        = "/api/update_song_request_history_" + externalAPIKeyPath
	defaultTargetBaseURL = "https://www.yefeiye.space"
)

var logTimeZone = time.FixedZone("UTC+8", 8*60*60)

// externalAPISecret 由未纳入 Git 的 secret_local.go 在本地注入。
// 公开源码不包含真实 HMAC 密钥。
var externalAPISecret string

// Config 配置文件结构（与程序放在同一目录的 config.json）。
type Config struct {
	SongListURL          string `json:"song_list_url"`
	PushURL              string `json:"push_url"`
	TargetTime           string `json:"target_time"`
	LegacyLastFinishTime string `json:"last_finish_time,omitempty"`
	LegacyTargetTimeJS   string `json:"targetTime,omitempty"`
	LegacySongListURL    string `json:"歌单接口,omitempty"`
	LegacyPushURL        string `json:"推送接口,omitempty"`
	LegacyLastSync       string `json:"上次同步时间,omitempty"`
	LegacyLastFinishCN   string `json:"上次同步完成时间,omitempty"`
}

// Song 是 /api/song 返回的完整歌曲记录；提交时会转换成 SubmitRecord。
type Song struct {
	DBID                     int64   `json:"db_id"`
	IsLocked                 bool    `json:"is_locked"`
	IsSinging                bool    `json:"is_singing"`
	IsHalted                 bool    `json:"is_halted"`
	EventMsgID               string  `json:"event_msg_id"`
	SongName                 string  `json:"song_name"`
	Status                   int     `json:"status"`
	CreateTime               string  `json:"create_time"`
	FinishTime               string  `json:"finish_time"`
	IsSuperchat              bool    `json:"is_superchat"`
	SuperchatPrice           float64 `json:"superchat_price"`
	UserID                   int64   `json:"user_id"`
	UserOpenID               string  `json:"user_open_id"`
	UserPlatform             int     `json:"user_platform"`
	UserName                 string  `json:"user_name"`
	UserFace                 string  `json:"user_face"`
	GuardLevel               int     `json:"guard_level"`
	HasFanMedal              bool    `json:"has_fan_medal"`
	FanMedalLevel            int     `json:"fan_medal_level"`
	FanMedalName             string  `json:"fan_medal_name"`
	IsManualTop              bool    `json:"is_manual_top"`
	IsMarkedFinished         bool    `json:"is_marked_finished"`
	CurrentQueueOrder        int     `json:"current_queue_order"`
	CurrentScore             float64 `json:"current_score"`
	UserQuestCount           int     `json:"user_quest_count"`
	RelatedPlaylistSuggested bool    `json:"related_playlist_suggested"`
	CustomSortingScore       float64 `json:"custom_sorting_score"`
}

type listRequest struct {
	Take          int    `json:"take"`
	Skip          int    `json:"skip"`
	SongName      string `json:"song_name"`
	UserName      string `json:"user_name"`
	UserID        string `json:"user_id"`
	SongNameExact bool   `json:"song_name_exact"`
	ValidStatus   []int  `json:"valid_status"`
}

type listResponse struct {
	Songs []Song `json:"songs"`
	Total int    `json:"total"`
}

// SubmitRecord 与目标服务器接口的数据结构一致；Time 最终写入 request_time，
// 使用每条歌曲自身的原始 create_time。
type SubmitRecord struct {
	Song string `json:"song"`
	Time string `json:"time"`
	DBID int64  `json:"db_id"`
}

type submitResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func defaultConfig() Config {
	return Config{
		SongListURL: "http://127.0.0.1:33452" + songPath,
		PushURL:     defaultTargetBaseURL + targetAPIPath,
	}
}

// configPathForExecutable 返回便携式配置路径：Windows/Linux 与可执行文件
// 同目录；macOS 应用包则放在 .app 同目录，避免修改签名后的应用包内容。
func configPathForExecutable(executablePath, goos string) string {
	executableDir := filepath.Dir(executablePath)
	if goos == "darwin" && filepath.Base(executableDir) == "MacOS" {
		contentsDir := filepath.Dir(executableDir)
		if filepath.Base(contentsDir) == "Contents" {
			appDir := filepath.Dir(contentsDir)
			return filepath.Join(filepath.Dir(appDir), configFileName)
		}
	}
	return filepath.Join(executableDir, configFileName)
}

func appConfigPath() (string, error) {
	executablePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("获取程序路径失败: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executablePath); resolveErr == nil {
		executablePath = resolved
	}
	return configPathForExecutable(executablePath, runtime.GOOS), nil
}

// loadConfig 读取指定配置；不存在时尝试迁移旧版当前目录配置，否则创建默认配置。
func loadConfig(configPath string) (Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := defaultConfig()
			legacyPath := configFileName
			legacyAbs, _ := filepath.Abs(legacyPath)
			configAbs, _ := filepath.Abs(configPath)
			if legacyAbs != configAbs {
				if legacyData, legacyErr := os.ReadFile(legacyPath); legacyErr == nil {
					if decodeErr := json.Unmarshal(legacyData, &cfg); decodeErr != nil {
						return cfg, fmt.Errorf("解析旧配置文件 %s 失败: %w", legacyPath, decodeErr)
					}
				} else if !os.IsNotExist(legacyErr) {
					return cfg, fmt.Errorf("读取旧配置文件 %s 失败: %w", legacyPath, legacyErr)
				}
			}
			normalizeConfig(&cfg)
			if saveErr := saveConfig(configPath, cfg); saveErr != nil {
				return cfg, fmt.Errorf("创建配置文件失败: %w", saveErr)
			}
			return cfg, nil
		}
		return Config{}, fmt.Errorf("读取配置文件 %s 失败: %w", configPath, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("解析配置文件 %s 失败: %w", configPath, err)
	}
	normalizeConfig(&cfg)
	return cfg, nil
}

func normalizeConfig(cfg *Config) {
	d := defaultConfig()
	if cfg.SongListURL == "" && cfg.LegacySongListURL != "" {
		cfg.SongListURL = cfg.LegacySongListURL
	}
	if cfg.PushURL == "" && cfg.LegacyPushURL != "" {
		cfg.PushURL = cfg.LegacyPushURL
	}
	if cfg.TargetTime == "" {
		legacyCursor := cfg.LegacyTargetTimeJS
		if legacyCursor == "" {
			legacyCursor = cfg.LegacyLastFinishTime
		}
		if legacyCursor == "" {
			legacyCursor = cfg.LegacyLastFinishCN
		}
		if legacyCursor == "" {
			legacyCursor = cfg.LegacyLastSync
		}
		if legacyCursor != "" {
			// 旧版精确 finish_time 游标迁移成 create_time 的 UTC+8 日期游标。
			// 向下取整到当天零点只会安全地重传当天数据，不会漏数。
			if day, err := toDayStart(legacyCursor); err == nil {
				cfg.TargetTime = day
			} else {
				cfg.TargetTime = legacyCursor
			}
		}
	}
	if cfg.SongListURL == "" {
		cfg.SongListURL = d.SongListURL
	} else if strings.HasSuffix(cfg.SongListURL, legacySongPath) {
		cfg.SongListURL = strings.TrimSuffix(cfg.SongListURL, legacySongPath) + songPath
	}
	if cfg.PushURL == "" {
		cfg.PushURL = d.PushURL
	}
	cfg.LegacySongListURL = ""
	cfg.LegacyPushURL = ""
	cfg.LegacyLastSync = ""
	cfg.LegacyLastFinishTime = ""
	cfg.LegacyLastFinishCN = ""
	cfg.LegacyTargetTimeJS = ""
}

func saveConfig(configPath string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(configPath, data, 0o644)
}

func configSaveError(configPath string, err error) string {
	return fmt.Sprintf(
		"保存配置失败: %v（配置路径: %s）。请确认程序所在目录可写；macOS 请先将应用复制出 DMG，Windows 请勿放在 Program Files。",
		err, configPath,
	)
}

func normalizeEndpointURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("URL 不能为空")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("必须是包含主机的 http 或 https URL")
	}
	return u.String(), nil
}

func configFromURLInputs(songListURL, pushURL, targetTime string) (Config, error) {
	songListURL, err := normalizeEndpointURL(songListURL)
	if err != nil {
		return Config{}, fmt.Errorf("歌单接口 URL 无效: %w", err)
	}
	pushURL, err = normalizeEndpointURL(pushURL)
	if err != nil {
		return Config{}, fmt.Errorf("推送接口 URL 无效: %w", err)
	}
	return Config{
		SongListURL: songListURL,
		PushURL:     pushURL,
		TargetTime:  targetTime,
	}, nil
}

func main() {
	// 无 GUI 模式：直接执行同步流程，便于测试和脚本调用。
	if len(os.Args) > 1 && os.Args[1] == "-cli" {
		runSyncCLI()
		return
	}
	runGUI()
}

func runSyncCLI() {
	configPath, err := appConfigPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, "出错:", err)
		os.Exit(1)
	}
	cfg, err := loadConfig(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "出错:", err)
		os.Exit(1)
	}
	fmt.Printf("配置文件: %s  create_time 日期游标: %q\n", configPath, cfg.TargetTime)
	_, newTargetTime, err := syncSongs(cfg.SongListURL, cfg.PushURL, cfg.TargetTime, func(s string) {
		fmt.Println(s)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "出错:", err)
		os.Exit(1)
	}
	if newTargetTime != cfg.TargetTime {
		cfg.TargetTime = newTargetTime
		if err := saveConfig(configPath, cfg); err != nil {
			fmt.Fprintln(os.Stderr, configSaveError(configPath, err))
			os.Exit(1)
		}
		fmt.Println("已更新配置文件 target_time 游标 =", newTargetTime)
	}
	fmt.Println("== 同步完成")
}

func runGUI() {
	a := app.New()
	a.Settings().SetTheme(newChineseTheme())
	w := a.NewWindow("歌单同步客户端")
	w.Resize(fyne.NewSize(700, 580))

	configPath, configPathErr := appConfigPath()
	cfg := defaultConfig()
	var configLoadErr error
	if configPathErr == nil {
		cfg, configLoadErr = loadConfig(configPath)
	} else {
		configLoadErr = configPathErr
	}

	listURLInput := widget.NewEntry()
	listURLInput.SetText(cfg.SongListURL)
	listURLInput.SetPlaceHolder("例如 http://127.0.0.1:33452/api/song")

	pushURLInput := widget.NewEntry()
	pushURLInput.SetText(cfg.PushURL)
	pushURLInput.SetPlaceHolder("例如 https://example.com/api/update_song_request_history_xxx")

	log := widget.NewMultiLineEntry()
	log.SetPlaceHolder("点击「同步歌单」后这里会显示同步进度和结果")
	log.Wrapping = fyne.TextWrapWord
	log.Disable() // 只读日志
	if configLoadErr != nil {
		appendLogUI(log, "加载配置失败，将使用默认配置: "+configLoadErr.Error())
	}

	status := widget.NewLabel("就绪")

	saveCurrentConfig := func() bool {
		nextCfg, err := configFromURLInputs(listURLInput.Text, pushURLInput.Text, cfg.TargetTime)
		if err != nil {
			appendLogUI(log, "保存配置失败: "+err.Error())
			return false
		}
		if configPath == "" {
			appendLogUI(log, "保存配置失败: 无法确定程序所在目录")
			return false
		}
		if err := saveConfig(configPath, nextCfg); err != nil {
			appendLogUI(log, configSaveError(configPath, err))
			return false
		}
		cfg = nextCfg
		listURLInput.SetText(cfg.SongListURL)
		pushURLInput.SetText(cfg.PushURL)
		return true
	}

	var btn, saveBtn *widget.Button
	saveBtn = widget.NewButton("保存配置", func() {
		status.SetText("保存中...")
		if !saveCurrentConfig() {
			status.SetText("保存失败")
			return
		}
		appendLogUI(log, fmt.Sprintf("配置已保存: %s", configPath))
		appendLogUI(log, fmt.Sprintf("推送接口: %s", cfg.PushURL))
		appendLogUI(log, fmt.Sprintf("歌单接口: %s", cfg.SongListURL))
		status.SetText("配置已保存")
	})

	btn = widget.NewButton("同步歌单", func() {
		btn.Disable()
		saveBtn.Disable()
		if !saveCurrentConfig() {
			status.SetText("失败")
			btn.Enable()
			saveBtn.Enable()
			return
		}
		status.SetText("同步中...")

		// 按钮回调本身就在 Fyne UI 线程，必须直接更新控件。
		// 这里不能调用 fyne.DoAndWait，否则启用 fyneDo 迁移后 UI 线程会等待自己而死锁。
		appendLogUI(log, "== 开始同步歌单（单个请求 5 秒超时保护）")
		appendLogUI(log, fmt.Sprintf("歌单接口: %s", cfg.SongListURL))
		appendLogUI(log, fmt.Sprintf("推送接口: %s", cfg.PushURL))
		appendLogUI(log, fmt.Sprintf("create_time 日期游标: %s", orEmpty(cfg.TargetTime)))
		appendLogUI(log, fmt.Sprintf("配置文件: %s", configPath))

		go func() {
			_, newTargetTime, syncErr := syncSongs(cfg.SongListURL, cfg.PushURL, cfg.TargetTime, func(s string) {
				appendLogFromBackground(log, s)
			})
			if syncErr != nil {
				appendLogFromBackground(log, "出错: "+syncErr.Error())
				fyne.DoAndWait(func() {
					status.SetText("失败")
					btn.Enable()
					saveBtn.Enable()
				})
				return
			}
			if newTargetTime != cfg.TargetTime {
				cfg.TargetTime = newTargetTime
				if saveErr := saveConfig(configPath, cfg); saveErr != nil {
					appendLogFromBackground(log, configSaveError(configPath, saveErr))
				} else {
					appendLogFromBackground(log, "已更新配置文件 target_time 游标 = "+newTargetTime)
				}
			}
			appendLogFromBackground(log, "== 同步完成")
			fyne.DoAndWait(func() {
				status.SetText("完成")
				btn.Enable()
				saveBtn.Enable()
			})
		}()
	})
	btn.Importance = widget.HighImportance
	pinkSyncButton := container.NewThemeOverride(btn, newPinkButtonTheme())

	info := container.NewVBox(
		widget.NewLabelWithStyle("歌单同步", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewLabel("歌单接口完整 URL（从 config 读取，可修改）："),
		listURLInput,
		widget.NewLabel("推送接口完整 URL（协议、主机、端口、路径均可修改）："),
		pushURLInput,
		container.NewHBox(saveBtn),
		pinkSyncButton,
		status,
	)

	logArea := newLogArea(log)
	content := container.NewBorder(info, nil, nil, nil, logArea)

	w.SetContent(content)
	w.ShowAndRun()
}

// newLogArea keeps the title at the top and gives the log entry all remaining
// vertical space, including space added when the window is resized.
func newLogArea(log *widget.Entry) *fyne.Container {
	blackTextLog := container.NewThemeOverride(log, newLogTheme())
	return container.NewBorder(
		widget.NewLabelWithStyle("同步日志", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		nil, nil, nil,
		blackTextLog,
	)
}

func orEmpty(s string) string {
	if s == "" {
		return "(空)"
	}
	return s
}

// appendLogUI 直接更新日志，只能从 Fyne UI 线程调用。
func appendLogUI(log *widget.Entry, s string) {
	log.SetText(prependLogText(log.Text, s, time.Now()))
}

func prependLogText(existing, message string, at time.Time) string {
	timestamp := at.In(logTimeZone).Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s UTC+8] %s", timestamp, strings.TrimSpace(message))
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return line + "\n"
	}
	return line + "\n" + existing + "\n"
}

// appendLogFromBackground 把后台 goroutine 的日志更新切回 Fyne UI 线程。
func appendLogFromBackground(log *widget.Entry, s string) {
	fyne.DoAndWait(func() {
		appendLogUI(log, s)
	})
}

// parseSongTime 解析接口返回的时间戳：带时区时尊重原时区；无时区时明确按 UTC+8，
// 避免运行机器的系统时区改变日期游标。
func parseSongTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, logTimeZone); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("不支持的时间格式")
}

// toDayStart 将 create_time 归一化为 UTC+8 当天零点，与 sync.js 的 targetTime 语义一致。
func toDayStart(value string) (string, error) {
	t, err := parseSongTime(value)
	if err != nil {
		return "", err
	}
	t = t.In(logTimeZone)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, logTimeZone).Format("2006-01-02 15:04:05"), nil
}

// syncSongs 按 sync.js 的 create_time 日期游标同步：
//   - 首次每页 100 条，之后每页 20 条，只查询 valid_status=[1]；
//   - 提交结构固定为 {song,time,db_id}，time 原样使用该歌曲的 create_time；
//   - 游标当天的数据允许重复提交，由目标服务器按 db_id 幂等；
//   - 当实际 pageMax 早于 targetTime 时提前停止；
//   - 全部页面提交成功且同步前后均无 status=0 歌曲，才返回可持久化的新游标。
func syncSongs(listURL, pushURL, targetTime string, onLog func(string)) ([]Song, string, error) {
	client := &http.Client{Timeout: httpTimeout}

	if targetTime != "" {
		normalized, err := toDayStart(targetTime)
		if err != nil {
			return nil, "", fmt.Errorf("target_time 游标格式无效 %q: %w", targetTime, err)
		}
		targetTime = normalized
	}

	if err := ensureAllSongsFinished(client, listURL, "同步前"); err != nil {
		return nil, targetTime, err
	}

	take := pageSize
	if targetTime == "" {
		take = firstRunPageSize
	}
	skip := 0
	pages := 0
	fetched := 0
	synced := []Song{}
	maxTargetTime := targetTime
	for {
		pages++
		if pages > maxPages {
			return nil, targetTime, fmt.Errorf("已达到最大分页数 %d，请检查接口返回的 total 是否正常", maxPages)
		}
		req := listRequest{
			Take:          take,
			Skip:          skip,
			SongName:      "",
			UserName:      "",
			UserID:        "",
			SongNameExact: false,
			ValidStatus:   []int{1},
		}
		if onLog != nil {
			onLog(fmt.Sprintf("请求歌单接口 (skip=%d, take=%d)", skip, take))
		}
		resp, err := fetchSongPage(client, listURL, req)
		if err != nil {
			return nil, targetTime, err
		}
		fetched += len(resp.Songs)

		// 必须从本页真实数据计算，不能像原 sync.js 那样从 cfg.targetTime 初始化；
		// 否则 pageMax 永远不会小于 targetTime，提前停止条件永远不成立。
		pageMax := ""
		pageRecords := make([]SubmitRecord, 0, len(resp.Songs))
		pageSongs := make([]Song, 0, len(resp.Songs))
		for _, s := range resp.Songs {
			if s.Status != 1 {
				return nil, targetTime, fmt.Errorf("歌单接口返回了非 status=1 的记录: db_id=%d status=%d", s.DBID, s.Status)
			}
			day, err := toDayStart(s.CreateTime)
			if err != nil {
				return nil, targetTime, fmt.Errorf("create_time 格式无效 %q（db_id=%d）: %w", s.CreateTime, s.DBID, err)
			}
			if pageMax == "" || day > pageMax {
				pageMax = day
			}
			if targetTime == "" || day >= targetTime {
				pageSongs = append(pageSongs, s)
				pageRecords = append(pageRecords, SubmitRecord{Song: s.SongName, Time: s.CreateTime, DBID: s.DBID})
			}
		}

		if targetTime != "" && pageMax != "" && pageMax < targetTime {
			if onLog != nil {
				onLog(fmt.Sprintf("本页最新 create_time 日期 %s 早于游标 %s，停止继续翻页", pageMax, targetTime))
			}
			break
		}
		if pageMax > maxTargetTime {
			maxTargetTime = pageMax
		}

		if len(pageRecords) > 0 {
			if onLog != nil {
				onLog(fmt.Sprintf("POST %s 推送本页 %d 条数据", pushURL, len(pageRecords)))
			}
			if err := submitSongRecords(client, pushURL, pageRecords); err != nil {
				return nil, targetTime, err
			}
			synced = append(synced, pageSongs...)
		}
		if onLog != nil {
			onLog(fmt.Sprintf("本页共 %d 条，提交 %d 条，累计读取 %d / total %d", len(resp.Songs), len(pageRecords), fetched, resp.Total))
		}
		if len(resp.Songs) < take || (resp.Total > 0 && fetched >= resp.Total) {
			break
		}
		skip += take
	}

	if err := ensureAllSongsFinished(client, listURL, "同步后"); err != nil {
		return nil, targetTime, err
	}

	if len(synced) == 0 {
		if onLog != nil {
			onLog("没有需要提交的数据")
		}
		return nil, targetTime, nil
	}
	if onLog != nil {
		onLog(fmt.Sprintf("推送成功，共提交 %d 条（游标当天数据可能按 db_id 幂等重复）", len(synced)))
	}
	return synced, maxTargetTime, nil
}

func fetchSongPage(client *http.Client, listURL string, req listRequest) (listResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return listResponse{}, err
	}
	var resp listResponse
	if err := postJSON(client, listURL, body, &resp); err != nil {
		return listResponse{}, err
	}
	return resp, nil
}

// ensureAllSongsFinished 防止 status=0 的歌曲稍后变成 status=1 后落在已推进游标的旧日期。
func ensureAllSongsFinished(client *http.Client, listURL, stage string) error {
	resp, err := fetchSongPage(client, listURL, listRequest{
		Take:          1,
		Skip:          0,
		SongName:      "",
		UserName:      "",
		UserID:        "",
		SongNameExact: false,
		ValidStatus:   []int{0},
	})
	if err != nil {
		return fmt.Errorf("%s检查未完成歌曲失败: %w", stage, err)
	}
	if resp.Total > 0 || len(resp.Songs) > 0 {
		return fmt.Errorf("%s仍有未完成歌曲（status=0），本次不推进 target_time 游标，请全部完成后再同步", stage)
	}
	return nil
}

func signedPushURL(rawURL string, timestamp int64) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("推送接口 URL 无效: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("推送接口 URL 必须是包含主机的 http 或 https URL")
	}
	timestampText := strconv.FormatInt(timestamp, 10)
	mac := hmac.New(sha256.New, []byte(externalAPISecret))
	_, _ = mac.Write([]byte(timestampText))
	q := u.Query()
	q.Set("timestamp", timestampText)
	q.Set("sign", fmt.Sprintf("%x", mac.Sum(nil)))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func submitSongRecords(client *http.Client, pushURL string, records []SubmitRecord) error {
	if len(records) == 0 {
		return nil
	}
	if externalAPISecret == "" {
		return fmt.Errorf("未配置接口签名密钥，请根据 secret_local.go.example 创建 secret_local.go")
	}
	payload, err := json.Marshal(records)
	if err != nil {
		return fmt.Errorf("生成推送数据失败: %w", err)
	}
	signedURL, err := signedPushURL(pushURL, time.Now().Unix())
	if err != nil {
		return err
	}
	var result submitResponse
	if err := postJSON(client, signedURL, payload, &result); err != nil {
		return fmt.Errorf("提交失败: %w", err)
	}
	if result.Code != "success" {
		message := strings.TrimSpace(result.Message)
		if message == "" {
			message = "未知错误"
		}
		return fmt.Errorf("提交失败: %s", message)
	}
	return nil
}

// postJSON 发送 JSON POST 请求；out 非 nil 时解析响应 JSON。
func postJSON(client *http.Client, url string, body []byte, out any) error {
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("请求 %s 失败: %w", url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("读取 %s 响应失败: %w", url, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%s 返回状态码 %d: %s", url, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("解析 %s 响应失败: %w", url, err)
		}
	}
	return nil
}
