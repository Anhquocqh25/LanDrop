package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "Windows-PC"
	}

	homeDir, _ := os.UserHomeDir()
	saveDir := filepath.Join(homeDir, "Downloads", "LanDrop")

	ln, port, err := listenAvailablePort(48901, 48920)
	if err != nil {
		return
	}

	selfID := randID()
	state := NewAppState(selfID, hostname, port, saveDir)

	disc := NewDiscovery(selfID, hostname, port, func(peers []Peer) {
		state.broadcastSSE("peers", peers)
	})
	state.discovery = disc
	disc.Start()
	defer disc.Stop()

	srv := &http.Server{
		Handler:           state.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		_ = srv.Serve(ln)
	}()

	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	appCmd := openAppWindow(url)

	if appCmd != nil {
		// Wait for either the app window to close or /api/quit.
		doneCh := make(chan struct{})
		go func() {
			_ = appCmd.Wait()
			close(doneCh)
		}()
		select {
		case <-doneCh:
		case <-state.quitCh:
		}
	} else {
		<-state.quitCh
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	_ = os.RemoveAll(filepath.Join(os.TempDir(), "LanDropShared"))
}

func listenAvailablePort(start, end int) (net.Listener, int, error) {
	for p := start; p <= end; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", p))
		if err == nil {
			return ln, p, nil
		}
	}
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return nil, 0, err
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

func openAppWindow(url string) *exec.Cmd {
	edgePaths := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("LocalAppData"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}

	profileDir := filepath.Join(os.TempDir(), "LanDropEdgeProfile")
	for _, p := range edgePaths {
		if _, err := os.Stat(p); err == nil {
			cmd := exec.Command(p,
				"--app="+url,
				"--user-data-dir="+profileDir,
				"--window-size=980,720",
				"--no-first-run",
				"--no-default-browser-check",
			)
			if err := cmd.Start(); err == nil {
				return cmd
			}
		}
	}

	// Fallback to default browser
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	return nil
}
