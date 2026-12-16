package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppEndpointsAndUpload(t *testing.T) {
	saveDir := t.TempDir()
	state := NewAppState("test-id", "Test-PC", 48901, saveDir)
	state.discovery = NewDiscovery("test-id", "Test-PC", 48901, nil)
	handler := state.Handler()

	// 1. /api/info
	req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/info, got %d", rec.Code)
	}
	var info map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("invalid json from /api/info: %v", err)
	}
	if info["deviceName"] != "Test-PC" {
		t.Fatalf("expected deviceName Test-PC, got %v", info["deviceName"])
	}

	// 2. /api/qr returns valid PNG
	reqQR := httptest.NewRequest(http.MethodGet, "/api/qr", nil)
	recQR := httptest.NewRecorder()
	handler.ServeHTTP(recQR, reqQR)
	if recQR.Code != http.StatusOK || !bytes.HasPrefix(recQR.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("expected valid PNG from /api/qr, got code=%d", recQR.Code)
	}

	// 3. /api/upload streams file & prevents path traversal
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("files", "../../evil/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("hello landrop"))
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, "/api/upload?sender=Phone", &body)
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	recUp := httptest.NewRecorder()
	handler.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusOK {
		t.Fatalf("expected 200 from /api/upload, got %d: %s", recUp.Code, recUp.Body.String())
	}

	savedFile := filepath.Join(saveDir, "hello.txt")
	got, err := os.ReadFile(savedFile)
	if err != nil || string(got) != "hello landrop" {
		t.Fatalf("expected file at %s, err=%v", savedFile, err)
	}

	// 4. Desktop UI vs Guest Share UI
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	reqRoot.RemoteAddr = "127.0.0.1:12345"
	recRoot := httptest.NewRecorder()
	handler.ServeHTTP(recRoot, reqRoot)
	if !strings.Contains(recRoot.Body.String(), "Thiết bị trong mạng LAN") {
		t.Fatalf("expected desktop UI for localhost")
	}

	reqGuest := httptest.NewRequest(http.MethodGet, "/", nil)
	reqGuest.RemoteAddr = "192.168.1.50:12345"
	recGuest := httptest.NewRecorder()
	handler.ServeHTTP(recGuest, reqGuest)
	if !strings.Contains(recGuest.Body.String(), "Gửi file lên máy tính") {
		t.Fatalf("expected guest share UI for LAN IP")
	}
}
