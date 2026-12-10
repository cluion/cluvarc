package bootstrap_test

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/examples/api/bootstrap"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/logging"
)

// newApp wires the app on an empty PostgreSQL schema and a temporary storage directory, logging to log.
// The session cookie is allowed over plain HTTP, since the test server does not use TLS.
// The test is skipped when PostgreSQL is not configured.
func newApp(t *testing.T, log io.Writer) (*bootstrap.App, *database.DB, string) {
	t.Helper()
	db := dbtest.Open(t, database.Postgres)
	cfg := bootstrap.DefaultConfig()
	cfg.HTTPAddr = "127.0.0.1:0"
	cfg.StorageDir = t.TempDir()
	cfg.SessionSecure = false
	a, err := bootstrap.New(cfg, db, logging.New(log))
	if err != nil {
		t.Fatal(err)
	}
	return a, db, cfg.StorageDir
}

// TestAPI runs the whole app on a real port: it registers and signs users in, checks that unauthorized
// requests are rejected, waits for the background jobs, then cancels the app and expects a clean shutdown.
func TestAPI(t *testing.T) {
	var logs lockedBuffer
	a, db, dir := newApp(t, &logs)
	if _, err := a.Migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	base := "http://" + waitAddr(t, a.Server.Addr)
	anon := &client{t: t, base: base}
	ada := &client{t: t, base: base}
	grace := &client{t: t, base: base}

	health := anon.expect("GET", "/health", "", 200, `{"status":"ok"}`)
	if health.header.Get("X-Content-Type-Options") != "nosniff" || health.header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("security headers missing: %v", health.header)
	}

	// Registration is public; the password never appears in a response.
	anon.expect("POST", "/users", `{"name":"Ada","email":"Ada@Example.com","password":"ada-secret-1"}`, 201, `{"id":1,"name":"Ada","email":"ada@example.com"}`)
	anon.expect("POST", "/users", `{"name":"Grace","email":"grace@example.com","password":"grace-secret-1"}`, 201, `{"id":2,"name":"Grace","email":"grace@example.com"}`)
	anon.expect("POST", "/users", `{"name":"Ada 2","email":"ADA@example.com","password":"another-pass"}`, 422, `{"field":"email","message":"is already registered"}`)
	anon.expect("POST", "/users", `{"name":"Short","email":"short@example.com","password":"short"}`, 422, `{"field":"password","message":"must be at least 8 characters"}`)

	// Everything else needs a signed-in user.
	anon.expect("GET", "/users", "", 401, `"detail":"authentication required"`)
	anon.expect("POST", "/orders", "", 401, `"detail":"authentication required"`)
	anon.expect("POST", "/tokens", `{"name":"cli"}`, 401, `"detail":"authentication required"`)

	// Wrong credentials get the same answer whether or not the email exists.
	anon.expect("POST", "/session", `{"email":"ada@example.com","password":"wrong-password"}`, 401, `"detail":"invalid email or password"`)
	// Unknown accounts answer as known ones do, and five wrong guesses at one stop the next.
	for range 5 {
		anon.expect("POST", "/session", `{"email":"nobody@example.com","password":"ada-secret-1"}`, 401, `"detail":"invalid email or password"`)
	}
	if r := anon.expect("POST", "/session", `{"email":"NOBODY@example.com","password":"ada-secret-1"}`, 429, `"detail":"too many sign-in attempts, try again later"`); r.header.Get("Retry-After") == "" {
		t.Error("an account out of attempts got a 429 without Retry-After")
	}
	ada.login("ada@example.com", "ada-secret-1")
	grace.login("grace@example.com", "grace-secret-1")
	if c := ada.cookie; !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie = %+v; want HttpOnly and SameSite=Lax", c)
	}

	// Signed-in users see each other's names but not their emails.
	ada.expect("GET", "/users", "", 200, `[{"id":1,"name":"Ada"},{"id":2,"name":"Grace"}]`)
	ada.expect("GET", "/users?limit=1&offset=1", "", 200, `[{"id":2,"name":"Grace"}]`)
	ada.expect("GET", "/users?limit=500", "", 422, `{"field":"limit","message":"must be at most 100"}`)
	ada.expect("GET", "/users/abc", "", 400, `"detail":"invalid path parameter \"id\""`)
	ada.expect("PATCH", "/users/2", "", 405, `"title":"Method Not Allowed"`)

	// Users may see and change only their own account.
	ada.expect("GET", "/users/2", "", 403, `"detail":"permission denied"`)
	ada.expect("PUT", "/users/2", `{"name":"Mallory","email":"grace@example.com"}`, 403, `"detail":"permission denied"`)
	ada.expect("DELETE", "/users/2", "", 403, `"detail":"permission denied"`)
	ada.expect("PUT", "/users/1", `{"name":"Ada Lovelace","email":"grace@example.com"}`, 422, `{"field":"email","message":"is already registered"}`)
	ada.expect("PUT", "/users/1", `{"name":"Ada Lovelace","email":"ada@example.com"}`, 200, `{"id":1,"name":"Ada Lovelace","email":"ada@example.com"}`)
	grace.expect("GET", "/users/2", "", 200, `{"id":2,"name":"Grace","email":"grace@example.com"}`)

	// Orders are placed for the signed-in user.
	ada.expect("POST", "/orders", "", 201, `{"id":1,"user_id":1}`)

	// A browser on another site cannot use Ada's session to change anything.
	forged := ada.call("POST", "/orders", "", "Sec-Fetch-Site", "cross-site")
	if forged.status != 403 || !strings.Contains(forged.body, "cross-origin request rejected") {
		t.Errorf("cross-site POST = %d %s, want 403", forged.status, forged.body)
	}

	// API tokens: the plaintext is returned once and works without the cookie.
	issued := ada.expect("POST", "/tokens", `{"name":"cli"}`, 201, `"name":"cli"`)
	var tok struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(issued.body), &tok); err != nil || tok.Token == "" {
		t.Fatalf("issued token %s: %v", issued.body, err)
	}
	cli := &client{t: t, base: base, bearer: tok.Token}
	cli.expect("GET", "/users/1", "", 200, `"name":"Ada Lovelace"`)
	ada.expect("GET", "/tokens", "", 200, `"name":"cli"`)
	// A leaked token cannot create more tokens or delete the account.
	cli.expect("POST", "/tokens", `{"name":"more"}`, 403, `"detail":"an API token cannot be used for this action"`)
	cli.expect("GET", "/tokens", "", 403, `"detail":"an API token cannot be used for this action"`)
	cli.expect("DELETE", "/users/1", "", 403, `"detail":"an API token cannot be used for this action"`)
	(&client{t: t, base: base, bearer: "not-a-token"}).expect("GET", "/users/1", "", 401, `"detail":"authentication required"`)
	tokenPath := "/tokens/" + strconv.FormatInt(tok.ID, 10)
	grace.expect("DELETE", tokenPath, "", 404, `"detail":"token not found"`)
	ada.expect("DELETE", tokenPath, "", 204, "")
	cli.expect("GET", "/users/1", "", 401, `"detail":"authentication required"`)

	// Signing out ends the session on the server, so a copied cookie stops working.
	stolen := *ada.cookie
	out := ada.expect("DELETE", "/session", "", 204, "")
	if len(out.cookies) != 1 || out.cookies[0].MaxAge >= 0 {
		t.Errorf("logout cookies = %v, want the cookie removed", out.cookies)
	}
	(&client{t: t, base: base, cookie: &stolen}).expect("GET", "/users", "", 401, `"detail":"authentication required"`)

	// Deleting the account signs the user out everywhere and removes their orders.
	ada.login("ada@example.com", "ada-secret-1")
	ada.expect("DELETE", "/users/1", "", 204, "")
	ada.expect("GET", "/users", "", 401, `"detail":"authentication required"`)
	var orders int
	if err := db.QueryRow("SELECT COUNT(*) FROM orders").Scan(&orders); err != nil || orders != 0 {
		t.Errorf("orders left = %d, %v; want 0", orders, err)
	}

	// One address cannot keep guessing passwords or registering accounts.
	limited := func(path, body string) {
		t.Helper()
		for range 10 {
			if r := anon.call("POST", path, body); r.status == 429 {
				if r.header.Get("Retry-After") == "" {
					t.Errorf("POST %s: 429 without Retry-After", path)
				}
				return
			}
		}
		t.Errorf("POST %s was never rate limited", path)
	}
	limited("/session", `{"email":"grace@example.com","password":"guess-1234"}`)
	limited("/users", `{"name":"Bot","email":"bot@example.com","password":"short"}`)

	// Each new user queued a welcome job; Ada's finds nothing to do if it runs after her deletion.
	waitFor(t, "the queued jobs to finish", func() bool {
		var n int
		return db.QueryRow("SELECT COUNT(*) FROM cluvarc_jobs").Scan(&n) == nil && n == 0
	})
	b, err := os.ReadFile(filepath.Join(dir, "outbox", "welcome-2.txt"))
	if want := "To: grace@example.com\n\nWelcome, Grace!\n"; err != nil || string(b) != want {
		t.Errorf("welcome message = %q, %v; want %q", b, err, want)
	}
	if logs.count("user created") != 2 || logs.count("user_id=2") == 0 {
		t.Errorf("log =\n%s\nwant a user created entry for each new user", logs.String())
	}
	if strings.Contains(logs.String(), "ada-secret-1") || strings.Contains(logs.String(), tok.Token) {
		t.Error("a password or token reached the log")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("app did not shut down")
	}
}

// TestSignedInDevices signs Ada in on three devices, lists them, and signs them out one at a time and all others at once.
// It runs an app of its own, since TestAPI uses up the sign-in rate limit.
func TestSignedInDevices(t *testing.T) {
	a, _, _ := newApp(t, io.Discard)
	if _, err := a.Migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	base := "http://" + waitAddr(t, a.Server.Addr)
	anon, laptop, phone, tablet, grace := &client{t: t, base: base}, &client{t: t, base: base}, &client{t: t, base: base}, &client{t: t, base: base}, &client{t: t, base: base}
	anon.expect("POST", "/users", `{"name":"Ada","email":"ada@example.com","password":"ada-secret-1"}`, 201, "")
	anon.expect("POST", "/users", `{"name":"Grace","email":"grace@example.com","password":"grace-secret-1"}`, 201, "")
	for _, c := range []*client{laptop, phone, tablet} {
		c.login("ada@example.com", "ada-secret-1")
	}
	grace.login("grace@example.com", "grace-secret-1")

	// devices lists the client's devices and returns the ID of the one marked current.
	devices := func(c *client) (all int, current string) {
		t.Helper()
		r := c.expect("GET", "/sessions", "", 200, `"user_agent":"Go-http-client/1.1"`)
		var list []struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		}
		if err := json.Unmarshal([]byte(r.body), &list); err != nil {
			t.Fatalf("GET /sessions = %s: %v", r.body, err)
		}
		for _, d := range list {
			if d.Current {
				current = d.ID
			}
		}
		return len(list), current
	}
	n, laptopID := devices(laptop)
	_, phoneID := devices(phone)
	if n != 3 || laptopID == "" || phoneID == "" || laptopID == phoneID {
		t.Fatalf("laptop sees %d devices, its own %q, the phone's own %q; want 3 and two different IDs", n, laptopID, phoneID)
	}

	// Grace cannot sign Ada's phone out, nor tell that it exists; Ada can.
	grace.expect("DELETE", "/sessions/"+phoneID, "", 404, `"detail":"session not found"`)
	laptop.expect("DELETE", "/sessions/"+phoneID, "", 204, "")
	phone.expect("GET", "/sessions", "", 401, `"detail":"authentication required"`)

	// Signing out the other devices keeps the laptop, and Grace's session is not Ada's to end.
	laptop.expect("DELETE", "/sessions/others", "", 204, "")
	tablet.expect("GET", "/sessions", "", 401, `"detail":"authentication required"`)
	if n, current := devices(laptop); n != 1 || current != laptopID {
		t.Errorf("after signing out the others, the laptop sees %d devices with itself %q; want only itself", n, current)
	}
	grace.expect("GET", "/sessions", "", 200, `"current":true`)

	// A leaked API token cannot sign the user out.
	issued := grace.expect("POST", "/tokens", `{"name":"cli"}`, 201, `"name":"cli"`)
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(issued.body), &tok); err != nil {
		t.Fatal(err)
	}
	(&client{t: t, base: base, bearer: tok.Token}).expect("DELETE", "/sessions/others", "", 403, `"detail":"an API token cannot be used for this action"`)

	// The laptop's own entry signs it out as DELETE /session does, removing the cookie.
	if out := laptop.expect("DELETE", "/sessions/"+laptopID, "", 204, ""); len(out.cookies) != 1 || out.cookies[0].MaxAge >= 0 {
		t.Errorf("signing out the current device set cookies %v; want the cookie removed", out.cookies)
	}
	laptop.expect("GET", "/sessions", "", 401, `"detail":"authentication required"`)
}

// TestMigrationsAreReproducible rolls every module back in reverse order and migrates again.
func TestMigrationsAreReproducible(t *testing.T) {
	a, _, _ := newApp(t, io.Discard)
	ctx := t.Context()
	rollbacks := []struct {
		module cluvarc.ModuleID
		steps  int
	}{{"order", 1}, {"user", 2}, {"framework.auth", 5}, {"framework.queue", 1}}
	for range 2 {
		done, err := a.Migrator.Up(ctx)
		if err != nil || len(done) != 9 {
			t.Fatalf("Up = %v, %v; want all nine migrations applied", done, err)
		}
		for _, r := range rollbacks {
			if _, err := a.Migrator.Rollback(ctx, r.module, r.steps); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// client sends requests as one caller, with a session cookie or an API token.
type client struct {
	t      *testing.T
	base   string
	cookie *http.Cookie
	bearer string
}

type response struct {
	status  int
	body    string
	header  http.Header
	cookies []*http.Cookie
}

// call sends one request; header holds extra header names and values in pairs.
func (c *client) call(method, path, body string, header ...string) response {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return response{status: resp.StatusCode, body: string(b), header: resp.Header, cookies: resp.Cookies()}
}

// expect sends a request and checks its status and that the body contains want.
func (c *client) expect(method, path, body string, status int, want string) response {
	c.t.Helper()
	r := c.call(method, path, body)
	if r.status != status || !strings.Contains(r.body, want) {
		c.t.Errorf("%s %s = %d %s, want %d containing %s", method, path, r.status, r.body, status, want)
	}
	return r
}

// login signs in and keeps the session cookie for later requests.
func (c *client) login(email, password string) {
	c.t.Helper()
	r := c.expect("POST", "/session", `{"email":"`+email+`","password":"`+password+`"}`, 204, "")
	if len(r.cookies) != 1 {
		c.t.Fatalf("login set cookies %v, want one session cookie", r.cookies)
	}
	c.cookie = r.cookies[0]
}

// waitAddr waits until the server has started listening, since Run starts it in the background.
func waitAddr(t *testing.T, addr func() net.Addr) string {
	t.Helper()
	waitFor(t, "the server to listen", func() bool { return addr() != nil })
	return addr().String()
}

// waitFor polls cond for up to 5 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockedBuffer collects log output written by concurrent requests and jobs.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) count(s string) int { return strings.Count(b.String(), s) }
