// Command load builds each framework's server and measures it over loopback HTTP:
// binary size, cold start, memory, throughput and latency percentiles.
//
// Run it from benchmarks/compare:
//
//	go run ./cmd/load -out results.json
//
// The load generator runs on the same machine as the server, so both share the CPU.
//
// With -scenario db, the apps answer the database scenario on the PostgreSQL database at DATABASE_URL;
// the table is recreated with 1000 rows before each app is measured:
//
//	DATABASE_URL=postgres://... go run ./cmd/load -scenario db -frameworks nethttp/db,cluvarc/db,gin/db,laravel/db
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
	"github.com/cluion/cluvarc/benchmarks/compare/scenario/sqldb"
)

type request struct {
	name, method, path string
	body               []byte
	want               int
}

var scenarios = map[string][]request{
	"http": {
		{"show", http.MethodGet, scenario.ShowPath, nil, http.StatusOK},
		{"create", http.MethodPost, scenario.CreatePath, scenario.Payload, http.StatusCreated},
	},
	"db": {
		{"show", http.MethodGet, scenario.DBShowPath, nil, http.StatusOK},
		{"create", http.MethodPost, scenario.DBCreatePath, scenario.Payload, http.StatusCreated},
	},
}

// resetTable recreates the database scenario's table with 1000 rows, so every app starts from the same data.
func resetTable() error {
	db, err := sqldb.Open()
	if err != nil {
		return err
	}
	defer db.Close()
	for _, q := range []string{
		"DROP TABLE IF EXISTS " + scenario.Table,
		"CREATE TABLE " + scenario.Table + " (id bigserial PRIMARY KEY, name text NOT NULL, email text NOT NULL)",
		"INSERT INTO " + scenario.Table + " (name, email) SELECT 'user ' || i, 'user' || i || '@example.com' FROM generate_series(1, 1000) AS i",
		"ANALYZE " + scenario.Table,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			return err
		}
	}
	return nil
}

type loadResult struct {
	Request     string  `json:"request"`
	Concurrency int     `json:"concurrency"`
	RPS         float64 `json:"rps"`
	Latency     struct {
		P50 float64 `json:"p50_ms"`
		P95 float64 `json:"p95_ms"`
		P99 float64 `json:"p99_ms"`
	} `json:"latency"`
	MaxRSSMB float64 `json:"max_rss_mb"`
}

type result struct {
	Framework   string       `json:"framework"`
	BinaryMB    float64      `json:"binary_mb"`
	ColdStartMS float64      `json:"cold_start_ms"`
	IdleRSSMB   float64      `json:"idle_rss_mb"`
	Load        []loadResult `json:"load"`
}

func main() {
	names := flag.String("frameworks", "nethttp,cluvarc,gin,goravel,laravel", "comma-separated framework directories")
	duration := flag.Duration("duration", 10*time.Second, "measured time per request and concurrency")
	warmup := flag.Duration("warmup", 2*time.Second, "unmeasured time before each measurement")
	concs := flag.String("concurrency", "1,64", "comma-separated numbers of concurrent clients")
	starts := flag.Int("starts", 15, "cold starts to take the median of")
	out := flag.String("out", "", "file for the results as JSON")
	scen := flag.String("scenario", "http", "http, or db for the database scenario")
	flag.Parse()
	requests, ok := scenarios[*scen]
	if !ok {
		log.Fatalf("unknown scenario %q", *scen)
	}

	var levels []int
	for s := range strings.SplitSeq(*concs, ",") {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			log.Fatalf("invalid concurrency %q", s)
		}
		levels = append(levels, n)
	}
	tmp, err := os.MkdirTemp("", "cluvarc-load-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmp)

	var results []result
	for name := range strings.SplitSeq(*names, ",") {
		if *scen == "db" {
			if err := resetTable(); err != nil {
				log.Fatalf("%s: reset table: %v", name, err)
			}
		}
		r, err := measure(name, requests, tmp, *starts, levels, *warmup, *duration)
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		results = append(results, r)
	}
	report(results)
	if *out != "" {
		b, err := json.MarshalIndent(results, "", "  ")
		if err == nil {
			err = os.WriteFile(*out, b, 0o644)
		}
		if err != nil {
			log.Fatal(err)
		}
	}
}

func measure(name string, requests []request, tmp string, starts int, levels []int, warmup, duration time.Duration) (result, error) {
	r := result{Framework: name}
	bin := filepath.Join(tmp, strings.ReplaceAll(name, "/", "-"))
	build := exec.Command("go", "build", "-trimpath", "-o", bin, ".")
	build.Dir = name
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return r, fmt.Errorf("build: %w", err)
	}
	info, err := os.Stat(bin)
	if err != nil {
		return r, err
	}
	r.BinaryMB = float64(info.Size()) / 1e6

	var times []float64
	for range starts {
		srv, took, err := start(bin, requests[0].path)
		if err != nil {
			return r, err
		}
		srv.stop()
		times = append(times, ms(took))
	}
	r.ColdStartMS = percentile(times, 50)

	srv, _, err := start(bin, requests[0].path)
	if err != nil {
		return r, err
	}
	defer srv.stop()
	time.Sleep(time.Second)
	if r.IdleRSSMB, err = rss(srv.cmd.Process.Pid); err != nil {
		return r, err
	}
	for _, req := range requests {
		for _, c := range levels {
			if _, err := run(srv, req, c, warmup); err != nil {
				return r, err
			}
			lr, err := run(srv, req, c, duration)
			if err != nil {
				return r, err
			}
			r.Load = append(r.Load, lr)
		}
	}
	return r, nil
}

type server struct {
	cmd  *exec.Cmd
	base string
}

func (s server) stop() {
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
}

// start runs the binary and returns once it answers GET path, with the time that took.
func start(bin, path string) (server, time.Duration, error) {
	addr, err := freeAddr()
	if err != nil {
		return server{}, 0, err
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ADDR="+addr)
	cmd.Stderr = os.Stderr
	s := server{cmd: cmd, base: "http://" + addr}
	client := &http.Client{Timeout: time.Second}
	begin := time.Now()
	if err := cmd.Start(); err != nil {
		return s, 0, err
	}
	for time.Since(begin) < 10*time.Second {
		resp, err := client.Get(s.base + path)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return s, time.Since(begin), nil
			}
		}
		time.Sleep(time.Millisecond)
	}
	s.stop()
	return s, 0, errors.New("server did not answer within 10s")
}

// run sends req from c clients for d and reports throughput, latency and the largest memory use seen.
func run(s server, req request, c int, d time.Duration) (loadResult, error) {
	lr := loadResult{Request: req.name, Concurrency: c}
	transport := &http.Transport{MaxIdleConnsPerHost: c, MaxConnsPerHost: c, DisableCompression: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()

	var maxRSS float64
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if v, err := rss(s.cmd.Process.Pid); err == nil {
					maxRSS = max(maxRSS, v)
				}
			}
		}
	}()

	latencies := make([][]float64, c)
	errs := make([]error, c)
	var wg sync.WaitGroup
	begin := time.Now()
	for i := range c {
		wg.Go(func() {
			for ctx.Err() == nil {
				t := time.Now()
				if err := send(client, s.base, req); err != nil {
					if ctx.Err() == nil {
						errs[i] = err
					}
					return
				}
				latencies[i] = append(latencies[i], ms(time.Since(t)))
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(begin)
	<-sampled
	if err := errors.Join(errs...); err != nil {
		return lr, err
	}
	all := slices.Concat(latencies...)
	lr.RPS = float64(len(all)) / elapsed.Seconds()
	lr.Latency.P50, lr.Latency.P95, lr.Latency.P99 = percentile(all, 50), percentile(all, 95), percentile(all, 99)
	lr.MaxRSSMB = maxRSS
	return lr, nil
}

func send(client *http.Client, base string, req request) error {
	r, err := http.NewRequest(req.method, base+req.path, bytes.NewReader(req.body))
	if err != nil {
		return err
	}
	if req.body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return err
	}
	if resp.StatusCode != req.want {
		return fmt.Errorf("%s: status %d, want %d", req.name, resp.StatusCode, req.want)
	}
	return nil
}

// rss returns the resident memory of a process in MB, as ps reports it in KB on Linux and macOS.
func rss(pid int) (float64, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return kb / 1024, err
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p/100))]
}

func report(results []result) {
	fmt.Println("| Framework | Binary (MB) | Cold start (ms) | Idle RSS (MB) |")
	fmt.Println("| --- | --: | --: | --: |")
	for _, r := range results {
		fmt.Printf("| %s | %.1f | %.1f | %.1f |\n", r.Framework, r.BinaryMB, r.ColdStartMS, r.IdleRSSMB)
	}
	fmt.Println()
	fmt.Println("| Framework | Request | Clients | Req/s | P50 (ms) | P95 (ms) | P99 (ms) | Max RSS (MB) |")
	fmt.Println("| --- | --- | --: | --: | --: | --: | --: | --: |")
	for _, r := range results {
		for _, l := range r.Load {
			fmt.Printf("| %s | %s | %d | %.0f | %.3f | %.3f | %.3f | %.1f |\n", r.Framework, l.Request, l.Concurrency, l.RPS, l.Latency.P50, l.Latency.P95, l.Latency.P99, l.MaxRSSMB)
		}
	}
}
