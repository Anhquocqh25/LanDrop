package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed ui/*
var uiFS embed.FS

type TransferItem struct {
	ID        string `json:"id"`
	Direction string `json:"direction"` // "in" or "out"
	FileName  string `json:"fileName"`
	Size      int64  `json:"size"`
	PeerName  string `json:"peerName"`
	SavedPath string `json:"savedPath,omitempty"`
	Timestamp string `json:"timestamp"`
}

type SharedFile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	DiskPath string `json:"-"`
}

type OfferRequest struct {
	SenderName string `json:"senderName"`
	FileCount  int    `json:"fileCount"`
	TotalSize  int64  `json:"totalSize"`
}

type pendingOffer struct {
	ID         string `json:"id"`
	SenderName string `json:"senderName"`
	FileCount  int    `json:"fileCount"`
	TotalSize  int64  `json:"totalSize"`
	ch         chan bool
}

type WebClient struct {
	IP   string `json:"ip"`
	Name string `json:"name"`
}

type AppState struct {
	SelfID     string
	DeviceName string
	Port       int
	SaveDir    string
	AutoAccept bool

	mu          sync.RWMutex
	history     []TransferItem
	sharedFiles map[string]SharedFile
	offers      map[string]*pendingOffer
	webClients  map[string]WebClient

	sseMu      sync.Mutex
	sseClients map[chan string]struct{}

	discovery *Discovery
	quitCh    chan struct{}
}

func NewAppState(selfID, deviceName string, port int, saveDir string) *AppState {
	_ = os.MkdirAll(saveDir, 0755)
	return &AppState{
		SelfID:      selfID,
		DeviceName:  deviceName,
		Port:        port,
		SaveDir:     saveDir,
		AutoAccept:  true,
		sharedFiles: make(map[string]SharedFile),
		offers:      make(map[string]*pendingOffer),
		webClients:  make(map[string]WebClient),
		sseClients:  make(map[chan string]struct{}),
		quitCh:      make(chan struct{}),
	}
}

func (s *AppState) broadcastSSE(event string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	msg := fmt.Sprintf("event: %s\ndata: %s\n\n", event, string(b))
	s.sseMu.Lock()
	for ch := range s.sseClients {
		select {
		case ch <- msg:
		default:
		}
	}
	s.sseMu.Unlock()
}

func (s *AppState) addHistory(item TransferItem) {
	s.mu.Lock()
	s.history = append([]TransferItem{item}, s.history...)
	if len(s.history) > 50 {
		s.history = s.history[:50]
	}
	s.mu.Unlock()
	s.broadcastSSE("history", item)
}

func (s *AppState) Handler() http.Handler {
	mux := http.NewServeMux()
	subUI, _ := fs.Sub(uiFS, "ui")

	// Serve Desktop UI for localhost, Guest/Mobile UI for LAN devices.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.FileServer(http.FS(subUI)).ServeHTTP(w, r)
			return
		}
		if isLocalRequest(r) {
			data, err := uiFS.ReadFile("ui/index.html")
			if err != nil {
				http.Error(w, "UI not found", 500)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		data, err := uiFS.ReadFile("ui/share.html")
		if err != nil {
			http.Error(w, "Share UI not found", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/share", func(w http.ResponseWriter, r *http.Request) {
		data, err := uiFS.ReadFile("ui/share.html")
		if err != nil {
			http.Error(w, "Share UI not found", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("/api/info", withCORS(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		info := map[string]any{
			"id":         s.SelfID,
			"deviceName": s.DeviceName,
			"localIP":    GetPrimaryLocalIP(),
			"port":       s.Port,
			"saveDir":    s.SaveDir,
			"autoAccept": s.AutoAccept,
			"shareURL":   fmt.Sprintf("http://%s:%d", GetPrimaryLocalIP(), s.Port),
			"peers":      s.discovery.Peers(),
			"webClients": s.listWebClients(),
			"history":    s.history,
			"shared":     s.listSharedFiles(),
		}
		s.mu.RUnlock()
		writeJSON(w, info)
	}))

	mux.HandleFunc("/api/settings", withCORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		var req struct {
			DeviceName *string `json:"deviceName"`
			AutoAccept *bool   `json:"autoAccept"`
			SaveDir    *string `json:"saveDir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		s.mu.Lock()
		if req.DeviceName != nil && strings.TrimSpace(*req.DeviceName) != "" {
			s.DeviceName = strings.TrimSpace(*req.DeviceName)
		}
		if req.AutoAccept != nil {
			s.AutoAccept = *req.AutoAccept
		}
		if req.SaveDir != nil && strings.TrimSpace(*req.SaveDir) != "" {
			dir := strings.TrimSpace(*req.SaveDir)
			if err := os.MkdirAll(dir, 0755); err == nil {
				s.SaveDir = dir
			}
		}
		s.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true})
	}))

	mux.HandleFunc("/api/qr", func(w http.ResponseWriter, r *http.Request) {
		url := fmt.Sprintf("http://%s:%d", GetPrimaryLocalIP(), s.Port)
		png, err := qrcode.Encode(url, qrcode.Medium, 256)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Streaming unsupported", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("Access-Control-Allow-Origin", "*")

		ch := make(chan string, 32)
		s.sseMu.Lock()
		s.sseClients[ch] = struct{}{}
		s.sseMu.Unlock()

		var remoteIP string
		if !isLocalRequest(r) {
			remoteIP, _, _ = net.SplitHostPort(r.RemoteAddr)
			if remoteIP == "" {
				remoteIP = r.RemoteAddr
			}
			s.mu.Lock()
			s.webClients[remoteIP] = WebClient{
				IP:   remoteIP,
				Name: detectClientName(r.UserAgent()),
			}
			s.mu.Unlock()
			s.broadcastSSE("webClients", s.listWebClients())
		}

		defer func() {
			s.sseMu.Lock()
			delete(s.sseClients, ch)
			s.sseMu.Unlock()
			if remoteIP != "" {
				s.mu.Lock()
				delete(s.webClients, remoteIP)
				s.mu.Unlock()
				s.broadcastSSE("webClients", s.listWebClients())
			}
		}()

		// Initial ping
		_, _ = fmt.Fprint(w, "event: ping\ndata: {}\n\n")
		flusher.Flush()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				_, _ = fmt.Fprint(w, msg)
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/api/offer", withCORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		var req OfferRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		s.mu.RLock()
		auto := s.AutoAccept
		s.mu.RUnlock()
		if auto {
			writeJSON(w, map[string]any{"accepted": true})
			return
		}

		offer := &pendingOffer{
			ID:         randID(),
			SenderName: req.SenderName,
			FileCount:  req.FileCount,
			TotalSize:  req.TotalSize,
			ch:         make(chan bool, 1),
		}
		s.mu.Lock()
		s.offers[offer.ID] = offer
		s.mu.Unlock()

		defer func() {
			s.mu.Lock()
			delete(s.offers, offer.ID)
			s.mu.Unlock()
		}()

		s.broadcastSSE("offer", offer)

		select {
		case accepted := <-offer.ch:
			writeJSON(w, map[string]any{"accepted": accepted})
		case <-time.After(30 * time.Second):
			writeJSON(w, map[string]any{"accepted": false, "reason": "timeout"})
		case <-r.Context().Done():
			return
		}
	}))

	mux.HandleFunc("/api/offer/respond", withCORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		var req struct {
			ID       string `json:"id"`
			Accepted bool   `json:"accepted"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		s.mu.RLock()
		offer, ok := s.offers[req.ID]
		s.mu.RUnlock()
		if ok {
			select {
			case offer.ch <- req.Accepted:
			default:
			}
		}
		writeJSON(w, map[string]any{"ok": true})
	}))

	// Streaming multipart upload directly to disk (low RAM usage even for multi-GB files).
	mux.HandleFunc("/api/upload", withCORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		reader, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "Invalid multipart request: "+err.Error(), 400)
			return
		}

		senderName := r.URL.Query().Get("sender")
		if senderName == "" {
			senderName, _, _ = net.SplitHostPort(r.RemoteAddr)
		}

		s.mu.RLock()
		saveDir := s.SaveDir
		s.mu.RUnlock()

		var saved []TransferItem
		buf := make([]byte, 256*1024)

		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			fileName := part.FileName()
			if fileName == "" {
				_ = part.Close()
				continue
			}

			cleanName := sanitizeRelPath(fileName)
			destPath := uniquePath(filepath.Join(saveDir, cleanName))
			if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
				_ = part.Close()
				http.Error(w, err.Error(), 500)
				return
			}

			out, err := os.Create(destPath)
			if err != nil {
				_ = part.Close()
				http.Error(w, err.Error(), 500)
				return
			}

			written, copyErr := io.CopyBuffer(out, part, buf)
			_ = out.Close()
			_ = part.Close()
			if copyErr != nil {
				_ = os.Remove(destPath)
				http.Error(w, copyErr.Error(), 500)
				return
			}

			item := TransferItem{
				ID:        randID(),
				Direction: "in",
				FileName:  filepath.Base(destPath),
				Size:      written,
				PeerName:  senderName,
				SavedPath: destPath,
				Timestamp: time.Now().Format("15:04:05"),
			}
			s.addHistory(item)
			saved = append(saved, item)
		}

		writeJSON(w, map[string]any{"ok": true, "files": saved})
	}))

	// Log outgoing transfer to history from local UI.
	mux.HandleFunc("/api/history/log", withCORS(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", 405)
			return
		}
		var item TransferItem
		if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		item.ID = randID()
		item.Timestamp = time.Now().Format("15:04:05")
		s.addHistory(item)
		writeJSON(w, map[string]any{"ok": true})
	}))

	// Shared files for QR / Mobile download.
	mux.HandleFunc("/api/shared", withCORS(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, s.listSharedFiles())
		case http.MethodPost:
			reader, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sharedDir := filepath.Join(os.TempDir(), "LanDropShared")
			_ = os.MkdirAll(sharedDir, 0755)
			buf := make([]byte, 256*1024)
			var added []SharedFile
			for {
				part, err := reader.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), 500)
					return
				}
				if part.FileName() == "" {
					_ = part.Close()
					continue
				}
				id := randID()
				baseName := filepath.Base(part.FileName())
				diskPath := filepath.Join(sharedDir, id+"_"+baseName)
				out, err := os.Create(diskPath)
				if err != nil {
					_ = part.Close()
					http.Error(w, err.Error(), 500)
					return
				}
				written, copyErr := io.CopyBuffer(out, part, buf)
				_ = out.Close()
				_ = part.Close()
				if copyErr != nil {
					_ = os.Remove(diskPath)
					http.Error(w, copyErr.Error(), 500)
					return
				}
				sf := SharedFile{ID: id, Name: baseName, Size: written, DiskPath: diskPath}
				s.mu.Lock()
				s.sharedFiles[id] = sf
				s.mu.Unlock()
				added = append(added, sf)
			}
			s.broadcastSSE("shared", s.listSharedFiles())
			writeJSON(w, map[string]any{"ok": true, "files": added})
		case http.MethodDelete:
			id := r.URL.Query().Get("id")
			s.mu.Lock()
			if id == "" {
				for _, sf := range s.sharedFiles {
					_ = os.Remove(sf.DiskPath)
				}
				s.sharedFiles = make(map[string]SharedFile)
			} else if sf, ok := s.sharedFiles[id]; ok {
				_ = os.Remove(sf.DiskPath)
				delete(s.sharedFiles, id)
			}
			s.mu.Unlock()
			s.broadcastSSE("shared", s.listSharedFiles())
			writeJSON(w, map[string]any{"ok": true})
		default:
			http.Error(w, "Method not allowed", 405)
		}
	}))

	mux.HandleFunc("/api/shared/download/", withCORS(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/shared/download/")
		s.mu.RLock()
		sf, ok := s.sharedFiles[id]
		s.mu.RUnlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, sf.Name))
		http.ServeFile(w, r, sf.DiskPath)
	}))

	mux.HandleFunc("/api/open-folder", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		dir := s.SaveDir
		s.mu.RUnlock()
		_ = exec.Command("explorer.exe", dir).Start()
		writeJSON(w, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		go func() {
			time.Sleep(150 * time.Millisecond)
			close(s.quitCh)
		}()
	})

	return mux
}

func (s *AppState) listSharedFiles() []SharedFile {
	out := make([]SharedFile, 0, len(s.sharedFiles))
	for _, f := range s.sharedFiles {
		out = append(out, f)
	}
	return out
}

func (s *AppState) listWebClients() []WebClient {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]WebClient, 0, len(s.webClients))
	for _, c := range s.webClients {
		out = append(out, c)
	}
	return out
}

func detectClientName(ua string) string {
	lower := strings.ToLower(ua)
	switch {
	case strings.Contains(lower, "android"):
		return "Điện thoại Android (Web)"
	case strings.Contains(lower, "iphone"), strings.Contains(lower, "ipad"):
		return "iPhone / iPad (Web)"
	case strings.Contains(lower, "windows"):
		return "Máy tính Windows (Web)"
	default:
		return "Thiết bị Web"
	}
}

func isLocalRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func randID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sanitizeRelPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(p, "/")
	var clean []string
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "file_" + strconv.FormatInt(time.Now().Unix(), 10)
	}
	return filepath.Join(clean...)
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(filepath.Base(path), ext)
	for i := 1; i < 10000; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return path
}
