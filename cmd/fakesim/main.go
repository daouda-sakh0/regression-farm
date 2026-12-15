// fakesim is the black-box "simulator". It must not import anything from internal/.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"
)

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func call(c *http.Client, url, path string, body any) (int, map[string]string) {
	b, _ := json.Marshal(body)
	resp, err := c.Post(url+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	var out map[string]string
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func main() {
	test := flag.String("test", "", "test name")
	seed := flag.Int64("seed", 0, "seed")
	server := flag.String("license-server", "", "license server URL")
	flag.Parse()

	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	c := &http.Client{Timeout: 5 * time.Second}

	code, body := call(c, *server, "/checkout", map[string]string{"holder": "fakesim:" + *test})
	if code != 200 {
		fmt.Println("LICENSE ERROR: no license available")
		os.Exit(3)
	}
	token := body["token"]
	fmt.Printf("LICENSE CHECKOUT token=%s\n", token)

	lost := make(chan struct{})
	go func() {
		for range time.Tick(5 * time.Second) {
			if code, _ := call(c, *server, "/heartbeat", map[string]string{"token": token}); code == 404 {
				close(lost)
				return
			}
		}
	}()

	pct := func(k string) bool { return r.Intn(100) < envInt(k, 0) }
	median := time.Duration(envInt("RUNTIME_MEDIAN_MS", 3000)) * time.Millisecond
	runtime := sampleRuntime(r, median, time.Second, 60*time.Second)

	if pct("HANG_PCT") {
		select {}
	}
	if pct("OOM_PCT") {
		var hog [][]byte
		for {
			b := make([]byte, 16<<20)
			for i := range b {
				b[i] = 1
			}
			hog = append(hog, b)
		}
	}
	crash := pct("CRASH_PCT")
	toolCrash := pct("TOOL_CRASH_PCT")

	select {
	case <-time.After(runtime / 2):
	case <-lost:
		fmt.Println("LICENSE LOST: heartbeat rejected")
		os.Exit(4)
	}
	if crash {
		syscall.Kill(os.Getpid(), syscall.SIGKILL) // leaks the license
		os.Exit(137)                               // as PID 1 in a container, self-SIGKILL is ignored
	}
	if toolCrash {
		fmt.Println("segfault in simulator kernel")
		call(c, *server, "/checkin", map[string]string{"token": token})
		os.Exit(139)
	}
	select {
	case <-time.After(runtime - runtime/2):
	case <-lost:
		fmt.Println("LICENSE LOST: heartbeat rejected")
		os.Exit(4)
	}
	if wd := os.Getenv("WORKDIR"); wd != "" {
		os.WriteFile(wd+"/"+*test+".log", []byte("sim log\n"), 0o644)
	}

	fail := outcome(*test, *seed, envInt("DESIGN_FAIL_PCT", 3), envInt("FLAKY_PCT", 1), r)
	call(c, *server, "/checkin", map[string]string{"token": token})
	if fail {
		fmt.Println("TEST FAILED: assertion mismatch")
		os.Exit(1)
	}
	fmt.Println("TEST PASSED")
}
