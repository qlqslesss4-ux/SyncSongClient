package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	externalAPISecret = "unit-test-secret"
	os.Exit(m.Run())
}

func TestDecodeSubmitRecords(t *testing.T) {
	body := []byte(`[
  {"song":"7","time":"2026-08-08T02:39:23.26025","db_id":25},
  {"song":"7","time":"2026-08-08T03:07:48.756502","db_id":29}
]`)
	records, err := decodeSubmitRecords(body)
	if err != nil {
		t.Fatalf("decodeSubmitRecords: %v", err)
	}
	if len(records) != 2 || records[0].Song != "7" || records[0].DBID != 25 || records[1].DBID != 29 {
		t.Fatalf("records=%+v", records)
	}
}

func TestDecodeSubmitRecordsRejectsWrongShape(t *testing.T) {
	for _, body := range []string{
		`{"song":"7","time":"2026-08-08T02:39:23.26025","db_id":25}`,
		`[{"song":"","time":"2026-08-08T02:39:23.26025","db_id":25}]`,
		`{"song":`,
	} {
		if _, err := decodeSubmitRecords([]byte(body)); err == nil {
			t.Fatalf("无效请求应返回错误: %s", body)
		}
	}
}

func TestValidateSignature(t *testing.T) {
	now := time.Unix(1786156789, 0)
	timestamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(externalAPISecret))
	_, _ = mac.Write([]byte(timestamp))
	sign := fmt.Sprintf("%x", mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, targetAPIPath+"?timestamp="+timestamp+"&sign="+sign, nil)
	if err := validateSignature(req, now); err != nil {
		t.Fatalf("有效签名被拒绝: %v", err)
	}

	bad := httptest.NewRequest(http.MethodPost, targetAPIPath+"?timestamp="+timestamp+"&sign=bad", nil)
	if err := validateSignature(bad, now); err == nil {
		t.Fatal("错误签名应被拒绝")
	}

	oldTimestamp := strconv.FormatInt(now.Add(-6*time.Minute).Unix(), 10)
	old := httptest.NewRequest(http.MethodPost, targetAPIPath+"?timestamp="+oldTimestamp+"&sign=x", nil)
	if err := validateSignature(old, now); err == nil {
		t.Fatal("超过 5 分钟的 timestamp 应被拒绝")
	}
}

func TestHandlePushMatchesActualAPI(t *testing.T) {
	now := time.Now().Unix()
	timestamp := strconv.FormatInt(now, 10)
	mac := hmac.New(sha256.New, []byte(externalAPISecret))
	_, _ = mac.Write([]byte(timestamp))
	sign := fmt.Sprintf("%x", mac.Sum(nil))
	body := `[{"song":"7","time":"2026-08-08T02:39:23.26025","db_id":25}]`
	req := httptest.NewRequest(http.MethodPost, targetAPIPath+"?timestamp="+timestamp+"&sign="+sign, strings.NewReader(body))
	w := httptest.NewRecorder()
	handlePush(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var result map[string]string
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result["code"] != "success" {
		t.Fatalf("response=%v", result)
	}
}
