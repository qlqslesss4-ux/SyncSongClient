package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"time"
)

const (
	externalAPIKeyPath = "a3f7b2c14d5e6f7a8b9c0d1e2f3a4b5c"
	targetAPIPath      = "/api/update_song_request_history_" + externalAPIKeyPath
	maxTimestampSkew   = 5 * time.Minute
)

// externalAPISecret 由未纳入 Git 的 secret_local.go 在本地注入。
var externalAPISecret string

// Song 与客户端保持一致的一条歌单记录。
type Song struct {
	SongName       string `json:"song_name"`
	Count          int    `json:"count"`
	LastFinishTime string `json:"last_finish_time"`
	LastQuestTime  string `json:"last_quest_time"`
}

// SubmitRecord 与实际提交结构一致，Time 使用歌曲 create_time 并作为 request_time 保存。
type SubmitRecord struct {
	Song string `json:"song"`
	Time string `json:"time"`
	DBID int64  `json:"db_id"`
}

type listRequest struct {
	Take         int    `json:"take"`
	Skip         int    `json:"skip"`
	SongName     string `json:"song_name"`
	FinishedOnly bool   `json:"finished_only"`
}

type listResponse struct {
	Songs []Song `json:"songs"`
	Total int    `json:"total"`
}

// songs 模拟数据：与你提供的接口返回一致（21 首歌）。
var songs = []Song{
	{"1", 2, "2026-08-08T01:28:00.733513", "2026-08-08T01:27:58.314679"},
	{"9", 1, "2026-08-08T01:25:28.674212", "2026-08-08T01:24:19.085057"},
	{"8", 1, "2026-08-08T01:25:28.332535", "2026-08-08T01:24:15.606444"},
	{"7", 1, "2026-08-08T01:25:28.005935", "2026-08-08T01:24:12.138283"},
	{"6", 1, "2026-08-08T01:25:27.687835", "2026-08-08T01:24:08.229886"},
	{"5", 1, "2026-08-08T01:25:27.286865", "2026-08-08T01:24:03.719895"},
	{"4", 1, "2026-08-08T01:25:26.893082", "2026-08-08T01:23:57.515371"},
	{"3", 1, "2026-08-08T01:25:11.196275", "2026-08-08T01:23:52.987282"},
	{"21", 1, "2026-08-08T01:25:35.735948", "2026-08-08T01:25:04.179108"},
	{"20", 1, "2026-08-08T01:25:35.311883", "2026-08-08T01:25:01.860665"},
	{"2", 1, "2026-08-08T01:25:10.326457", "2026-08-08T01:23:50.360107"},
	{"19", 1, "2026-08-08T01:25:34.036786", "2026-08-08T01:24:58.93504"},
	{"18", 1, "2026-08-08T01:25:33.620513", "2026-08-08T01:24:56.791101"},
	{"17", 1, "2026-08-08T01:25:33.277605", "2026-08-08T01:24:54.563323"},
	{"16", 1, "2026-08-08T01:25:32.944237", "2026-08-08T01:24:51.954785"},
	{"15", 1, "2026-08-08T01:25:34.881963", "2026-08-08T01:24:49.500153"},
	{"14", 1, "2026-08-08T01:25:32.45164", "2026-08-08T01:24:46.952028"},
	{"13", 1, "2026-08-08T01:25:31.559994", "2026-08-08T01:24:44.120134"},
	{"12", 1, "2026-08-08T01:25:30.772915", "2026-08-08T01:24:36.982147"},
	{"11", 1, "2026-08-08T01:25:29.954565", "2026-08-08T01:24:32.352509"},
	{"10", 1, "2026-08-08T01:25:29.061963", "2026-08-08T01:24:26.64383"},
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/song/group/song", handleSongs)
	mux.HandleFunc(targetAPIPath, handlePush)

	log.Println("server listening on http://127.0.0.1:8080")
	log.Println("接口:")
	log.Println("  POST /api/song/group/song  歌单分页接口（模拟，支持 take/skip）")
	log.Printf("  POST %s?timestamp=...&sign=...  sync.js 兼容推送接口", targetAPIPath)
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", mux))
}

// handleSongs 歌单分页接口（模拟真实接口）：按 last_finish_time 降序返回（最新完成在前）。
func handleSongs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req listRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	take := req.Take
	if take <= 0 {
		take = 20
	}
	skip := req.Skip
	if skip < 0 {
		skip = 0
	}

	sorted := make([]Song, len(songs))
	copy(sorted, songs)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].LastFinishTime > sorted[j].LastFinishTime
	})

	start := skip
	if start > len(sorted) {
		start = len(sorted)
	}
	end := start + take
	if end > len(sorted) {
		end = len(sorted)
	}

	resp := listResponse{Songs: sorted[start:end], Total: len(sorted)}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// handlePush 模拟实际目标接口：验证 timestamp/sign 并接受 {song,time,db_id} 数组。
func handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := validateSignature(r, time.Now()); err != nil {
		writeJSONError(w, http.StatusUnauthorized, err.Error())
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	recs, err := decodeSubmitRecords(body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}

	log.Printf("收到 POST %s，数据 %d 字节，共 %d 条歌曲记录：", targetAPIPath, len(body), len(recs))
	for _, s := range recs {
		encoded, marshalErr := json.Marshal(s)
		if marshalErr != nil {
			log.Printf("  序列化歌曲记录失败: %v", marshalErr)
			continue
		}
		log.Printf("  %s", encoded)
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `{"code":"success"}`)
}

func decodeSubmitRecords(body []byte) ([]SubmitRecord, error) {
	var recs []SubmitRecord
	if err := json.Unmarshal(body, &recs); err != nil {
		return nil, fmt.Errorf("请求体必须是歌曲记录数组: %w", err)
	}
	for i, rec := range recs {
		if rec.DBID <= 0 || rec.Song == "" || rec.Time == "" {
			return nil, fmt.Errorf("第 %d 条记录缺少 song、time 或 db_id", i+1)
		}
	}
	return recs, nil
}

func validateSignature(r *http.Request, now time.Time) error {
	if externalAPISecret == "" {
		return fmt.Errorf("服务端未配置接口签名密钥")
	}
	timestampText := r.URL.Query().Get("timestamp")
	signature := r.URL.Query().Get("sign")
	timestamp, err := strconv.ParseInt(timestampText, 10, 64)
	if err != nil || signature == "" {
		return fmt.Errorf("timestamp 或 sign 无效")
	}
	requestTime := time.Unix(timestamp, 0)
	if delta := now.Sub(requestTime); delta > maxTimestampSkew || delta < -maxTimestampSkew {
		return fmt.Errorf("timestamp 超出允许的 5 分钟范围")
	}
	mac := hmac.New(sha256.New, []byte(externalAPISecret))
	_, _ = mac.Write([]byte(timestampText))
	want := fmt.Sprintf("%x", mac.Sum(nil))
	if !hmac.Equal([]byte(signature), []byte(want)) {
		return fmt.Errorf("sign 无效")
	}
	return nil
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": "error", "message": message})
}
