package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/go-text/typesetting/font"
)

func TestMain(m *testing.M) {
	externalAPISecret = "unit-test-secret"
	os.Exit(m.Run())
}

func TestChineseThemeFontsContainChineseGlyphs(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()

	theme := newChineseTheme()
	for _, style := range []fyne.TextStyle{{}, {Bold: true}} {
		resource := theme.Font(style)
		face, err := font.ParseTTF(bytes.NewReader(resource.Content()))
		if err != nil {
			t.Fatalf("解析字体 %s 失败: %v", resource.Name(), err)
		}
		for _, r := range "歌单同步日志" {
			if _, ok := face.NominalGlyph(r); !ok {
				t.Errorf("字体 %s 不包含字符 %q", resource.Name(), r)
			}
		}
	}
}

func TestLogAreaExpandsVertically(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()

	log := widget.NewMultiLineEntry()
	area := newLogArea(log)
	minHeight := log.MinSize().Height
	area.Resize(fyne.NewSize(600, 400))
	if log.Size().Height <= minHeight {
		t.Fatalf("日志框没有随容器向下扩展: height=%v, min=%v", log.Size().Height, minHeight)
	}
}

func TestLogThemeUsesBlackTextOnWhiteBackground(t *testing.T) {
	lt := newLogTheme()
	if got := color.NRGBAModel.Convert(lt.Color(theme.ColorNameDisabled, theme.VariantLight)).(color.NRGBA); got != (color.NRGBA{A: 0xff}) {
		t.Fatalf("日志文字颜色=%v，期望黑色", got)
	}
	if got := color.NRGBAModel.Convert(lt.Color(theme.ColorNameInputBackground, theme.VariantDark)).(color.NRGBA); got != (color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}) {
		t.Fatalf("日志背景颜色=%v，期望白色", got)
	}
}

func TestSyncButtonThemeUsesPinkPrimaryColor(t *testing.T) {
	pt := newPinkButtonTheme()
	got := color.NRGBAModel.Convert(pt.Color(theme.ColorNamePrimary, theme.VariantLight)).(color.NRGBA)
	want := color.NRGBA{R: 0xff, G: 0x5c, B: 0xa8, A: 0xff}
	if got != want {
		t.Fatalf("同步按钮主色=%v，期望粉色 %v", got, want)
	}
}

func testSong(id int64, name, createTime, finishTime string) Song {
	return Song{
		DBID:               id,
		EventMsgID:         fmt.Sprintf("event-%d", id),
		SongName:           name,
		Status:             1,
		CreateTime:         createTime,
		FinishTime:         finishTime,
		UserName:           "主播",
		IsManualTop:        true,
		IsMarkedFinished:   true,
		CustomSortingScore: 100000000,
	}
}

type testSyncServer struct {
	server            *httptest.Server
	mu                sync.Mutex
	completed         []Song
	pendingResponses  [][]Song
	pendingCalls      int
	completedRequests []listRequest
	pushed            []SubmitRecord
	pushRequests      int
	failPush          bool
}

func newTestSyncServer(t *testing.T, completed []Song) *testSyncServer {
	t.Helper()
	state := &testSyncServer{completed: completed}
	mux := http.NewServeMux()
	mux.HandleFunc(songPath, func(w http.ResponseWriter, r *http.Request) {
		var req listRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		var source []Song
		switch {
		case reflect.DeepEqual(req.ValidStatus, []int{0}):
			if state.pendingCalls < len(state.pendingResponses) {
				source = state.pendingResponses[state.pendingCalls]
			}
			state.pendingCalls++
		case reflect.DeepEqual(req.ValidStatus, []int{1}):
			state.completedRequests = append(state.completedRequests, req)
			source = state.completed
		default:
			http.Error(w, fmt.Sprintf("unexpected valid_status: %v", req.ValidStatus), http.StatusBadRequest)
			return
		}
		start := req.Skip
		if start < 0 {
			start = 0
		}
		if start > len(source) {
			start = len(source)
		}
		take := req.Take
		if take <= 0 {
			take = pageSize
		}
		end := start + take
		if end > len(source) {
			end = len(source)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listResponse{Songs: source[start:end], Total: len(source)})
	})
	mux.HandleFunc(targetAPIPath, func(w http.ResponseWriter, r *http.Request) {
		if err := verifyTestSignature(r); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		var records []SubmitRecord
		if err := json.NewDecoder(r.Body).Decode(&records); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		state.pushRequests++
		state.pushed = append(state.pushed, records...)
		w.Header().Set("Content-Type", "application/json")
		if state.failPush {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":"error","message":"mock failure"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"success"}`))
	})
	state.server = httptest.NewServer(mux)
	return state
}

func (s *testSyncServer) close()          { s.server.Close() }
func (s *testSyncServer) listURL() string { return s.server.URL + songPath }
func (s *testSyncServer) pushURL() string { return s.server.URL + targetAPIPath }

func verifyTestSignature(r *http.Request) error {
	timestamp := r.URL.Query().Get("timestamp")
	if _, err := strconv.ParseInt(timestamp, 10, 64); err != nil {
		return fmt.Errorf("invalid timestamp")
	}
	mac := hmac.New(sha256.New, []byte(externalAPISecret))
	_, _ = mac.Write([]byte(timestamp))
	want := fmt.Sprintf("%x", mac.Sum(nil))
	if !hmac.Equal([]byte(r.URL.Query().Get("sign")), []byte(want)) {
		return fmt.Errorf("invalid sign")
	}
	return nil
}

func TestSyncFirstRunUsesSyncJSSubmission(t *testing.T) {
	all := []Song{
		testSong(1, "同名歌", "2026-08-08T23:58:00.123456", "2026-08-09T00:01:00.000000"),
		testSong(2, "同名歌", "2026-08-08T01:23:50.360107", "2026-08-08T01:25:10.326457"),
		testSong(3, "另一首", "2026-08-07T20:30:00Z", "2026-08-08T04:31:00+08:00"),
	}
	srv := newTestSyncServer(t, all)
	defer srv.close()

	synced, newTarget, err := syncSongs(srv.listURL(), srv.pushURL(), "", nil)
	if err != nil {
		t.Fatalf("syncSongs: %v", err)
	}
	if len(synced) != 3 || len(srv.pushed) != 3 {
		t.Fatalf("synced=%d pushed=%d，期望均为 3", len(synced), len(srv.pushed))
	}
	want := []SubmitRecord{
		{Song: "同名歌", Time: "2026-08-08T23:58:00.123456", DBID: 1},
		{Song: "同名歌", Time: "2026-08-08T01:23:50.360107", DBID: 2},
		{Song: "另一首", Time: "2026-08-07T20:30:00Z", DBID: 3},
	}
	if !reflect.DeepEqual(srv.pushed, want) {
		t.Fatalf("request_time 未原样使用 create_time\n得到: %#v\n期望: %#v", srv.pushed, want)
	}
	if newTarget != "2026-08-08 00:00:00" {
		t.Fatalf("newTarget=%q", newTarget)
	}
	if len(srv.completedRequests) != 1 || srv.completedRequests[0].Take != firstRunPageSize {
		t.Fatalf("首次分页 take=%v，期望 %d", srv.completedRequests, firstRunPageSize)
	}
}

func TestSyncDateCursorRepeatsCursorDayAndAdvances(t *testing.T) {
	all := []Song{
		testSong(3, "next-day", "2026-08-09T00:05:00", "2026-08-09T00:06:00"),
		testSong(2, "cursor-day", "2026-08-08T23:58:00", "2026-08-09T00:01:00"),
		testSong(1, "old", "2026-08-07T12:00:00", "2026-08-07T12:01:00"),
	}
	srv := newTestSyncServer(t, all)
	defer srv.close()

	synced, newTarget, err := syncSongs(srv.listURL(), srv.pushURL(), "2026-08-08 00:00:00", nil)
	if err != nil {
		t.Fatalf("syncSongs: %v", err)
	}
	if len(synced) != 2 || len(srv.pushed) != 2 {
		t.Fatalf("synced=%+v pushed=%+v，期望重传游标日并提交次日数据", synced, srv.pushed)
	}
	if srv.pushed[0].DBID != 3 || srv.pushed[1].DBID != 2 {
		t.Fatalf("提交 db_id=%+v", srv.pushed)
	}
	if newTarget != "2026-08-09 00:00:00" {
		t.Fatalf("newTarget=%q", newTarget)
	}
	if srv.completedRequests[0].Take != pageSize {
		t.Fatalf("增量分页 take=%d，期望 %d", srv.completedRequests[0].Take, pageSize)
	}
}

func TestSyncEarlyStopUsesActualPageMax(t *testing.T) {
	all := make([]Song, 25)
	for i := 0; i < 20; i++ {
		all[i] = testSong(int64(100-i), fmt.Sprintf("cursor-%d", i), "2026-08-08T12:00:00", "2026-08-08T12:01:00")
	}
	for i := 20; i < len(all); i++ {
		all[i] = testSong(int64(100-i), fmt.Sprintf("old-%d", i), "2026-08-07T12:00:00", "2026-08-07T12:01:00")
	}
	srv := newTestSyncServer(t, all)
	defer srv.close()

	synced, newTarget, err := syncSongs(srv.listURL(), srv.pushURL(), "2026-08-08 00:00:00", nil)
	if err != nil {
		t.Fatalf("syncSongs: %v", err)
	}
	if len(srv.completedRequests) != 2 {
		t.Fatalf("请求页数=%d，期望读到旧页后停止", len(srv.completedRequests))
	}
	if len(synced) != 20 || len(srv.pushed) != 20 || srv.pushRequests != 1 {
		t.Fatalf("synced=%d pushed=%d pushRequests=%d", len(synced), len(srv.pushed), srv.pushRequests)
	}
	if newTarget != "2026-08-08 00:00:00" {
		t.Fatalf("newTarget=%q", newTarget)
	}
}

func TestSyncBlocksWhenUnfinishedBeforeSync(t *testing.T) {
	srv := newTestSyncServer(t, []Song{testSong(1, "finished", "2026-08-08T12:00:00", "2026-08-08T12:01:00")})
	pending := testSong(2, "pending", "2026-08-08T11:00:00", "")
	pending.Status = 0
	srv.pendingResponses = [][]Song{{pending}}
	defer srv.close()

	_, target, err := syncSongs(srv.listURL(), srv.pushURL(), "2026-08-08 00:00:00", nil)
	if err == nil || !strings.Contains(err.Error(), "status=0") {
		t.Fatalf("应阻止同步，err=%v", err)
	}
	if target != "2026-08-08 00:00:00" || srv.pushRequests != 0 {
		t.Fatalf("target=%q pushRequests=%d", target, srv.pushRequests)
	}
}

func TestSyncDoesNotAdvanceWhenSongAppearsDuringSync(t *testing.T) {
	srv := newTestSyncServer(t, []Song{testSong(1, "finished", "2026-08-09T12:00:00", "2026-08-09T12:01:00")})
	pending := testSong(2, "new-pending", "2026-08-08T11:00:00", "")
	pending.Status = 0
	srv.pendingResponses = [][]Song{nil, {pending}}
	defer srv.close()

	_, target, err := syncSongs(srv.listURL(), srv.pushURL(), "2026-08-08 00:00:00", nil)
	if err == nil || !strings.Contains(err.Error(), "同步后") {
		t.Fatalf("同步后出现未完成歌曲应报错，err=%v", err)
	}
	if target != "2026-08-08 00:00:00" {
		t.Fatalf("失败时游标推进为 %q", target)
	}
	if srv.pushRequests != 1 {
		t.Fatalf("已提交页面应保留并在下次按 db_id 幂等，pushRequests=%d", srv.pushRequests)
	}
}

func TestSyncPushFailureDoesNotAdvanceCursor(t *testing.T) {
	srv := newTestSyncServer(t, []Song{testSong(1, "x", "2026-08-09T12:00:00", "2026-08-09T12:01:00")})
	srv.failPush = true
	defer srv.close()

	_, target, err := syncSongs(srv.listURL(), srv.pushURL(), "2026-08-08 00:00:00", nil)
	if err == nil || !strings.Contains(err.Error(), "mock failure") {
		t.Fatalf("推送失败应返回目标错误，err=%v", err)
	}
	if target != "2026-08-08 00:00:00" {
		t.Fatalf("推送失败后 target=%q", target)
	}
}

func TestSignedPushURLPreservesExistingQuery(t *testing.T) {
	got, err := signedPushURL("https://example.com/custom/path?room=1", 123456)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := http.NewRequest(http.MethodPost, got, nil)
	if u.URL.Path != "/custom/path" || u.URL.Query().Get("room") != "1" || u.URL.Query().Get("timestamp") != "123456" {
		t.Fatalf("签名 URL=%s", got)
	}
	if err := verifyTestSignature(u); err != nil {
		t.Fatalf("签名无效: %v", err)
	}
}

func TestLoadConfigCreatesEnglishDateCursorConfig(t *testing.T) {
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(oldWD) }()
	configPath := filepath.Join(dir, configFileName)

	cfg, err := loadConfig(configPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.TargetTime != "" || cfg.SongListURL != "http://127.0.0.1:33452"+songPath {
		t.Fatalf("默认配置=%+v", cfg)
	}
	if cfg.PushURL != defaultTargetBaseURL+targetAPIPath {
		t.Fatalf("默认推送接口=%q", cfg.PushURL)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `"target_time"`) || strings.Contains(text, `"last_finish_time"`) {
		t.Fatalf("配置字段不正确: %s", text)
	}
	if strings.Contains(text, "歌单接口") || strings.Contains(text, "推送接口") || strings.Contains(text, "上次同步") {
		t.Fatalf("配置不应包含中文 key: %s", text)
	}
}

func TestLoadConfigMigratesFinishTimeToUTC8Day(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, configFileName)
	legacy := []byte(`{
  "歌单接口": "http://127.0.0.1:33452/api/song/group/song",
  "推送接口": "http://127.0.0.1:8080/push",
  "last_finish_time": "2026-08-08T02:38:59.726799"
}`)
	if err := os.WriteFile(configPath, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(configPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.SongListURL != "http://127.0.0.1:33452/api/song" || cfg.TargetTime != "2026-08-08 00:00:00" {
		t.Fatalf("迁移配置=%+v", cfg)
	}
	if err := saveConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(configPath)
	if strings.Contains(string(data), "last_finish_time") || !strings.Contains(string(data), `"target_time": "2026-08-08 00:00:00"`) {
		t.Fatalf("迁移结果=%s", data)
	}
}

func TestConfigFromURLInputsKeepsCompleteURLs(t *testing.T) {
	cfg, err := configFromURLInputs(
		" https://songs.example.com/custom/song/list?room=1 ",
		"receiver.example.com:9443/custom/push/path?token=abc",
		"2026-08-08 00:00:00",
	)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SongListURL != "https://songs.example.com/custom/song/list?room=1" ||
		cfg.PushURL != "http://receiver.example.com:9443/custom/push/path?token=abc" ||
		cfg.TargetTime != "2026-08-08 00:00:00" {
		t.Fatalf("配置=%+v", cfg)
	}
}

func TestConfigFromURLInputsRejectsInvalidURL(t *testing.T) {
	for _, tt := range []struct{ songURL, pushURL string }{
		{"", "http://127.0.0.1:8080/push"},
		{"http://127.0.0.1:33452/api/song", ""},
		{"http://127.0.0.1:33452/api/song", "ftp://127.0.0.1/push"},
	} {
		if _, err := configFromURLInputs(tt.songURL, tt.pushURL, ""); err == nil {
			t.Fatalf("无效 URL 应返回错误: %+v", tt)
		}
	}
}

func TestConfigPathForExecutable(t *testing.T) {
	for _, tt := range []struct{ executablePath, goos, want string }{
		{"/Users/liuwei/fyne-http-client/SongSyncClient.app/Contents/MacOS/fyne-http-client", "darwin", "/Users/liuwei/fyne-http-client/config.json"},
		{"/opt/SongSyncClient/fyne-http-client", "linux", "/opt/SongSyncClient/config.json"},
	} {
		if got := configPathForExecutable(tt.executablePath, tt.goos); got != tt.want {
			t.Fatalf("configPathForExecutable()=%q，期望 %q", got, tt.want)
		}
	}
}

func TestPrependLogTextUsesUTC8AndNewestFirst(t *testing.T) {
	firstAt := time.Date(2026, 8, 8, 0, 1, 2, 999_000_000, time.UTC)
	text := prependLogText("", "第一条", firstAt)
	text = prependLogText(text, "第二条", firstAt.Add(time.Second))
	want := "[2026-08-08 08:01:03 UTC+8] 第二条\n[2026-08-08 08:01:02 UTC+8] 第一条\n"
	if text != want {
		t.Fatalf("日志内容=%q，期望 %q", text, want)
	}
}

func TestSyncTimeout(t *testing.T) {
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(songPath, func(w http.ResponseWriter, r *http.Request) { <-release })
	srv := httptest.NewServer(mux)
	defer func() { close(release); srv.Close() }()

	start := time.Now()
	_, _, err := syncSongs(srv.URL+songPath, srv.URL+targetAPIPath, "", nil)
	if err == nil {
		t.Fatal("挂起接口应返回错误")
	}
	lower := strings.ToLower(err.Error())
	if !strings.Contains(err.Error(), "超时") && !strings.Contains(lower, "timeout") {
		t.Errorf("错误信息应包含超时: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("超时保护未生效: %v", elapsed)
	}
}

func TestSyncMaxPages(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc(songPath, func(w http.ResponseWriter, r *http.Request) {
		var req listRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if reflect.DeepEqual(req.ValidStatus, []int{0}) {
			_ = json.NewEncoder(w).Encode(listResponse{})
			return
		}
		fullPage := make([]Song, pageSize)
		for i := range fullPage {
			fullPage[i] = testSong(int64(i+1), "x", "2026-08-08T01:39:00", "2026-08-08T01:40:00")
		}
		_ = json.NewEncoder(w).Encode(listResponse{Songs: fullPage, Total: 999999})
	})
	mux.HandleFunc(targetAPIPath, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"success"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	_, _, err := syncSongs(srv.URL+songPath, srv.URL+targetAPIPath, "2026-08-08 00:00:00", nil)
	if err == nil || !strings.Contains(err.Error(), "最大分页数") {
		t.Fatalf("应触发分页上限，err=%v", err)
	}
}
