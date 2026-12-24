//go:build unix

package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const surveyPayload = `{"totalCount":1,"page":1,"surveys":[{"code":"3544","title":"Barómetro"}]}`

// fullPipe returns a pipe whose buffer is already full, so the child's first write stalls.
func fullPipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fd := int(w.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	// Single bytes at the end fill the remainder that a larger write would refuse.
	for _, size := range []int{4096, 1} {
		chunk := bytes.Repeat([]byte("X"), size)
		for {
			if _, err := syscall.Write(fd, chunk); err != nil {
				break
			}
		}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	return r, w
}

// expectPromptExit terminates a stalled child and requires a normal non-zero exit.
func expectPromptExit(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Fatalf("the process ended before SIGTERM, so its output was not stalled: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if !errorAsExit(err, &exitErr) || exitErr.ExitCode() < 1 {
			t.Fatalf("exit = %v, want a non-zero exit code", err)
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the process hung on SIGTERM with a full output pipe")
	}
}

func TestSIGTERMWithFullPipes(t *testing.T) {
	bin := buildTestBinary(t)

	t.Run("stdout", func(t *testing.T) {
		served := make(chan struct{})
		var once sync.Once
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, surveyPayload)
			once.Do(func() { close(served) })
		}))
		defer srv.Close()
		pr, pw := fullPipe(t)
		defer pr.Close()
		cmd := exec.Command(bin, "surveys")
		cmd.Env = append(os.Environ(), "CIS_BASE_URL="+srv.URL)
		cmd.Stdout = pw
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = pw.Close()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatal("the process never requested the survey list")
		}
		expectPromptExit(t, cmd)
	})

	for name, env := range map[string]string{"stderr": "", "stderr during startup": "CIS_BASE_URL="} {
		t.Run(name, func(t *testing.T) {
			pr, pw := fullPipe(t)
			defer pr.Close()
			cmd := exec.Command(bin, "unknowncmd")
			if env != "" {
				cmd.Env = append(os.Environ(), env)
			}
			cmd.Stderr = pw
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			_ = pw.Close()
			expectPromptExit(t, cmd)
		})
	}
}

func TestSIGPIPE(t *testing.T) {
	bin := buildTestBinary(t)

	t.Run("closed stdout pipe exits 1 instead of SIGPIPE", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		_ = r.Close()
		defer w.Close()

		cmd := exec.Command(bin, "version")
		cmd.Stdout = w
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err = cmd.Run()
		var exitErr *exec.ExitError
		if !errorAsExit(err, &exitErr) {
			t.Fatalf("expected ExitError on closed stdout pipe, got %v", err)
		}
		ws := exitErr.Sys().(syscall.WaitStatus)
		if ws.Signaled() {
			t.Fatalf("process died by signal %v instead of exiting 1 via EPIPE", ws.Signal())
		}
		if exitErr.ExitCode() != 1 {
			t.Fatalf("expected exit code 1, got %d (stderr=%s)", exitErr.ExitCode(), stderr.String())
		}
		if !strings.Contains(stderr.String(), `"error"`) {
			t.Fatalf("expected JSON error envelope on stderr, got %q", stderr.String())
		}
	})
}
