package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type runRequest struct {
	Language  string `json:"language"`
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms"`
}

type runResponse struct {
	Status     string `json:"status"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

func runPython(code string, timeout time.Duration) (stdout string, stderr string, err error, duration time.Duration) {
	tmpDir, err := os.MkdirTemp("", "cerberus-job-*")
	if err != nil {
		return "", "", err, 0
	}
	defer os.RemoveAll(tmpDir)

	scriptPath := filepath.Join(tmpDir, "main.py")
	if err := os.WriteFile(scriptPath, []byte(code), 0644); err != nil {
		return "", "", err, 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	args := []string{
		"run", "--rm",
		"--network=none",
		"--memory=128m",
		"--cpus=0.5",
		"--pids-limit=32",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
		"-v", fmt.Sprintf("%s:/app:ro", tmpDir),
		"cerberus-python:latest",
	}

	start := time.Now()
	cmd := exec.CommandContext(ctx, "docker", args...)

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	duration = time.Since(start)

	if ctx.Err() == context.DeadlineExceeded {
		return outBuf.String(), errBuf.String(), fmt.Errorf("execution timed out after %s", timeout), duration
	}

	return outBuf.String(), errBuf.String(), runErr, duration
}

func runCpp(code string, timeout time.Duration) (stdout string, stderr string, err error, duration time.Duration) {
	tmpDir, err := os.MkdirTemp("", "cerberus-cpp-*")
	if err != nil {
		return "", "", err, 0
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "main.cpp")
	if err := os.WriteFile(srcPath, []byte(code), 0644); err != nil {
		return "", "", err, 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Компилируем во временную папку в памяти /tmp и запускаем бинарник
	// cmdStr := "g++ -O2 -std=c++20 /app/main.cpp -o /tmp/main && /tmp/main"
	// cmdStr := "g++ -O2 -std=c++20 /app/main.cpp -o /tmp/main && chmod +x /tmp/main && /tmp/main"
	cmdStr := "g++ -O2 -std=c++20 /app/main.cpp -o /run/bin/main && /run/bin/main"

	println("Command to run:", cmdStr)

	// args := []string{
	// 	"run", "--rm",
	// 	"--network=none",
	// 	"--memory=128m",
	// 	"--cpus=0.5",
	// 	"--pids-limit=32",
	// 	"--read-only",
	// 	"--tmpfs", "/tmp:rw,nosuid,size=32m",
	// 	"-v", fmt.Sprintf("%s:/app:ro", tmpDir),
	// 	"cerberus-cpp:latest",
	// 	"sh", "-c", cmdStr,
	// }
	args := []string{
		"run", "--rm",
		"--network=none",
		"--memory=128m",
		"--cpus=0.5",
		"--pids-limit=32",
		"--read-only",
		"--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
		"--tmpfs", "/run/bin:rw,exec,nosuid,size=32m",
		"-v", fmt.Sprintf("%s:/app:ro", tmpDir),
		"cerberus-cpp:latest",
		"sh", "-c", cmdStr,
	}

	start := time.Now()
	cmd := exec.CommandContext(ctx, "docker", args...)

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	duration = time.Since(start)

	if ctx.Err() == context.DeadlineExceeded {
		return outBuf.String(), errBuf.String(), fmt.Errorf("execution timed out after %s", timeout), duration
	}

	return outBuf.String(), errBuf.String(), runErr, duration
}

func classifyStatus(err error) string {
	if err == nil {
		return "ok"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "execution timed out"):
		return "timeout"
	case strings.Contains(msg, "exit status 137"):
		return "memory_limit_exceeded"
	default:
		return "runtime_error"
	}
}

func handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req runRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}

	if strings.TrimSpace(req.Code) == "" {
		http.Error(w, "code must not be empty", http.StatusBadRequest)
		return
	}

	timeout := 5 * time.Second
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
		if timeout > 30*time.Second {
			timeout = 30 * time.Second
		}
	}

	// 1. Определяем язык (если не передан — по умолчанию python)
	lang := strings.ToLower(strings.TrimSpace(req.Language))
	if lang == "" {
		lang = "python"
	}

	// 2. Объявляем переменные заранее, чтобы заполнить их внутри switch
	var stdout, stderr string
	var err error
	var duration time.Duration

	// 3. Выбираем запускатор под нужный язык
	switch lang {
	case "python":
		stdout, stderr, err, duration = runPython(req.Code, timeout)
	case "cpp", "c++":
		stdout, stderr, err, duration = runCpp(req.Code, timeout)
	default:
		http.Error(w, "unsupported language", http.StatusBadRequest)
		return
	}

	resp := runResponse{
		Status:     classifyStatus(err),
		Stdout:     stdout,
		Stderr:     stderr,
		DurationMs: duration.Milliseconds(),
	}
	if err != nil {
		resp.Error = err.Error()
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func main() {
	http.HandleFunc("/run", handleRun)

	addr := ":8080"
	log.Printf("Cerberus backend listening on %s", addr)
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatal(err)
	}
}
