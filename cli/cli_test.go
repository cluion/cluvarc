package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cluion/cluvarc"
	"github.com/cluion/cluvarc/cli"
	"github.com/cluion/cluvarc/database"
	"github.com/cluion/cluvarc/database/migration"
	"github.com/cluion/cluvarc/internal/dbtest"
	"github.com/cluion/cluvarc/queue"
	"github.com/cluion/cluvarc/scheduler"
	"github.com/cluion/cluvarc/web"
)

// record returns a command that stores the arguments it was called with.
func record(name string, got *[]string) cli.Command {
	return cli.Command{
		Name:  name,
		Usage: []cli.Usage{{Args: "[x]", Text: "do " + name}},
		Run: func(_ context.Context, args []string, out io.Writer) error {
			*got = append([]string{name}, args...)
			return nil
		},
	}
}

func TestRunSelectsTheLongestMatchingCommand(t *testing.T) {
	var got []string
	cmds := []cli.Command{record("queue", &got), record("queue work", &got), record("serve", &got)}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"queue", "work", "fast"}, "queue work fast"},
		{[]string{"queue", "list"}, "queue list"},
		{nil, "serve"},
	} {
		got = nil
		if err := cli.Run(t.Context(), tt.args, io.Discard, cmds...); err != nil || strings.Join(got, " ") != tt.want {
			t.Errorf("Run(%q) ran %q, %v; want %q", tt.args, got, err, tt.want)
		}
	}
}

func TestRunHelpAndUsageErrors(t *testing.T) {
	var got []string
	bad := cli.Command{
		Name:  "fussy",
		Usage: []cli.Usage{{Args: "<name>", Text: "needs a name"}},
		Run: func(context.Context, []string, io.Writer) error {
			return errors.Join(cli.ErrUsage, errors.New("missing name"))
		},
	}
	cmds := []cli.Command{record("route list", &got), bad}

	var out bytes.Buffer
	if err := cli.Run(t.Context(), []string{"help"}, &out, cmds...); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"route list [x]", "do route list", "fussy <name>", "needs a name"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help = %q, want it to contain %q", out.String(), want)
		}
	}

	err := cli.Run(t.Context(), []string{"route"}, io.Discard, cmds...)
	if !errors.Is(err, cli.ErrUsage) || !strings.Contains(err.Error(), `unknown command "route"`) {
		t.Errorf("partial name = %v, want an unknown command usage error", err)
	}
	out.Reset()
	if err := cli.Run(t.Context(), nil, &out, cmds...); err != nil || !strings.Contains(out.String(), "route list [x]") {
		t.Errorf("no arguments without serve = %v with %q, want the help", err, out.String())
	}
	err = cli.Run(t.Context(), []string{"fussy"}, io.Discard, cmds...)
	if !errors.Is(err, cli.ErrUsage) || !strings.Contains(err.Error(), "fussy <name>") {
		t.Errorf("command usage error = %v, want it to list the command's usage", err)
	}
}

// failing is an App that fails at once.
type failing struct{ err error }

func (f failing) Run(context.Context) error { return f.err }

// codeError is an error that chooses the exit code.
type codeError int

func (e codeError) Error() string { return "code " + strconv.Itoa(int(e)) }
func (e codeError) ExitCode() int { return int(e) }

func TestExit(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	served := cli.Run(t.Context(), nil, io.Discard, cli.Serve(failing{errors.New("database is down")}))
	worked := cli.Run(t.Context(), []string{"queue", "work"}, io.Discard, cli.App("queue work", "run jobs", failing{errors.New("worker stopped")}))
	coded := cli.Run(t.Context(), []string{"queue", "work"}, io.Discard, cli.App("queue work", "run jobs", failing{codeError(5)}))
	for _, tt := range []struct {
		err  error
		want int
	}{
		{nil, 0},
		{errors.Join(cli.ErrUsage, errors.New("bad")), 2},
		{served, 1},
		{worked, 1},
		{errors.New("no job 999"), 1},
		{fmt.Errorf("check failed: %w", codeError(4)), 4},
		{coded, 5},
		{codeError(0), 1},
		{codeError(-1), 1},
		{codeError(256), 1},
	} {
		if got := cli.Exit(log, tt.err); got != tt.want {
			t.Errorf("Exit(%v) = %d, want %d", tt.err, got, tt.want)
		}
	}
	// Only the Apps' errors are logged; the others go to stderr as text.
	if got := logs.String(); !strings.Contains(got, "database is down") || !strings.Contains(got, "worker stopped") || strings.Contains(got, "bad") || strings.Contains(got, "no job") {
		t.Errorf("log = %q; want only the Apps' errors logged", got)
	}
}

func TestMigrate(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	files := fstest.MapFS{
		"m/20261205100000_create_notes.up.sql":   {Data: []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY)")},
		"m/20261205100000_create_notes.down.sql": {Data: []byte("DROP TABLE notes")},
	}
	m, err := migration.New(db, migration.Source{Module: "app", FS: files, Dir: "m"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := cli.Migrate(m)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := cli.Run(t.Context(), append([]string{"migrate"}, args...), &out, cmd)
		return out.String(), err
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"status"}, "pending  app 20261205100000_create_notes  -\n"},
		{[]string{"up"}, "applied app 20261205100000_create_notes\n"},
		{[]string{"up", "app"}, "nothing applied\n"},
		{[]string{"status"}, "applied  app 20261205100000_create_notes  "},
		{[]string{"rollback", "app"}, "rolled back app 20261205100000_create_notes\n"},
	} {
		if out, err := run(tt.args...); err != nil || !strings.HasPrefix(out, tt.want) {
			t.Errorf("migrate %q = %q, %v; want %q", tt.args, out, err, tt.want)
		}
	}
	// A failure is reported only as the error, not also as "nothing rolled back".
	if out, err := run("rollback", "nope"); err == nil || out != "" {
		t.Errorf("migrate rollback nope = %q, %v; want only an error", out, err)
	}
	for _, args := range [][]string{nil, {"rollback"}, {"rollback", "app", "0"}, {"rollback", "app", "x"}, {"down"}} {
		if _, err := run(args...); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("migrate %q = %v, want a usage error", args, err)
		}
	}
	if _, err := run("rollback"); err == nil || !strings.Contains(err.Error(), "rollback needs a module") {
		t.Errorf("migrate rollback = %v, want it to ask for a module", err)
	}

	// A migration older than an applied one has no time, and the columns stay aligned.
	if _, err := run("up"); err != nil {
		t.Fatal(err)
	}
	files["m/20261205090000_create_tags.up.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE tags (id INTEGER PRIMARY KEY)")}
	files["m/20261205090000_create_tags.down.sql"] = &fstest.MapFile{Data: []byte("DROP TABLE tags")}
	late, err := migration.New(db, migration.Source{Module: "app", FS: files, Dir: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = cli.Run(t.Context(), []string{"migrate", "status"}, &out, cli.Migrate(late))
	lines := strings.Split(out.String(), "\n")
	if err != nil || len(lines) != 3 ||
		lines[0] != "out-of-order  app 20261205090000_create_tags   -" ||
		!strings.HasPrefix(lines[1], "applied       app 20261205100000_create_notes  2") {
		t.Errorf("migrate status with an out-of-order migration = %v\n%s", err, out.String())
	}
}

func TestQueue(t *testing.T) {
	db := dbtest.Open(t, database.SQLite)
	m, err := migration.New(db, queue.Migrations(database.SQLite))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := cli.Run(t.Context(), append([]string{"queue"}, args...), &out, cli.Queue(db))
		return out.String(), err
	}
	if out, err := run("failed"); out != "no failed jobs\n" || err != nil {
		t.Errorf("queue failed with none = %q, %v", out, err)
	}
	if out, err := run("stats"); out != "no jobs\n" || err != nil {
		t.Errorf("queue stats with none = %q, %v", out, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO cluvarc_jobs (job, payload, status, attempts, available_at, reserved_until, last_error, failed_at, created_at)
		VALUES ('mail.welcome', '{"secret":"x"}', 'failed', 3, 0, 0, 'smtp: timeout
retry later', 1, 0)`); err != nil {
		t.Fatal(err)
	}
	out, err := run("failed", "5")
	if err != nil || !strings.Contains(out, "mail.welcome  3") || !strings.Contains(out, "smtp: timeout ...\n") || strings.Contains(out, "secret") {
		t.Errorf("queue failed = %q, %v; want the first line of the error without the payload", out, err)
	}
	if out, err := run("retry", "1"); out != "job 1 will run again\n" || err != nil {
		t.Errorf("queue retry 1 = %q, %v", out, err)
	}
	if _, err := run("retry", "1"); err == nil || errors.Is(err, cli.ErrUsage) {
		t.Errorf("retrying a job that is no longer failed = %v, want a plain error", err)
	}
	if _, err := run("retry"); err == nil || !strings.Contains(err.Error(), "needs one job id") {
		t.Errorf("queue retry without an id = %v, want it to ask for the id", err)
	}
	if out, err := run("list"); err != nil || !strings.Contains(out, "1   mail.welcome  pending  0") {
		t.Errorf("queue list = %q, %v; want the retried job", out, err)
	}
	if out, err := run("stats"); err != nil || !strings.HasPrefix(out, "JOB           PENDING  RUNNING  FAILED  LONGEST WAIT\nmail.welcome  1        0        0       ") {
		t.Errorf("queue stats = %q, %v; want the retried job counted as pending", out, err)
	}
	if out, err := run("show", "1"); err != nil || !strings.Contains(out, "status:        pending") || !strings.Contains(out, `{"secret":"x"}`) {
		t.Errorf("queue show 1 = %q, %v; want the job with its payload", out, err)
	}
	for range 2 {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO cluvarc_jobs (job, payload, status, attempts, available_at, reserved_until, last_error, failed_at, created_at)
			VALUES ('mail.welcome', '{}', 'failed', 3, 0, 0, 'panic: nil map
goroutine 7', 1, 1)`); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := run("show", "2"); err != nil || !strings.HasSuffix(out, "error:\n  panic: nil map\n  goroutine 7\n") {
		t.Errorf("queue show 2 = %q, %v; want the whole error", out, err)
	}
	if out, err := run("forget", "2"); out != "job 2 deleted\n" || err != nil {
		t.Errorf("queue forget 2 = %q, %v", out, err)
	}
	// A pending job, such as one that no worker handles, can be deleted too, but not a running one.
	if out, err := run("forget", "1"); out != "job 1 deleted\n" || err != nil {
		t.Errorf("queue forget 1 of a pending job = %q, %v", out, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO cluvarc_jobs (job, payload, status, attempts, available_at, reserved_until, last_error, failed_at, created_at)
		VALUES ('mail.welcome', '{}', 'running', 1, 0, 4102444800000, '', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := run("forget", "4"); err == nil || err.Error() != "no failed or pending job 4" {
		t.Errorf("forgetting a running job = %v, want no failed or pending job 4", err)
	}
	if _, err := run("retry", "4"); err == nil || err.Error() != "no failed job 4" {
		t.Errorf("retrying a running job = %v, want no failed job 4", err)
	}
	if _, err := run("show", "99"); err == nil || err.Error() != "no job 99" {
		t.Errorf("queue show 99 = %v, want no job 99", err)
	}
	if out, err := run("flush"); out != "deleted 1 failed jobs\n" || err != nil {
		t.Errorf("queue flush = %q, %v", out, err)
	}
	if out, err := run("failed"); out != "no failed jobs\n" || err != nil {
		t.Errorf("queue failed after flush = %q, %v", out, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO cluvarc_jobs (job, payload, status, attempts, available_at, reserved_until, last_error, failed_at, created_at)
		VALUES ('mail.later', '{}', 'pending', 0, 4102444800000, 0, '', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if out, err := run("stats"); err != nil || !strings.Contains(out, "\nmail.later    1        0        0       -\n") {
		t.Errorf("queue stats = %q, %v; want no wait for a job that is not ready", out, err)
	}
	for _, args := range [][]string{nil, {"failed", "0"}, {"retry"}, {"retry", "x"}, {"retry", "1", "2"}, {"work"}, {"list", "0"}, {"list", "1", "2"}, {"show"}, {"forget", "x"}, {"flush", "x"}, {"stats", "x"}} {
		if _, err := run(args...); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("queue %q = %v, want a usage error", args, err)
		}
	}
}

func TestRoutes(t *testing.T) {
	r := web.NewRouter(slog.New(slog.DiscardHandler))
	ok := func(http.ResponseWriter, *http.Request) error { return nil }
	r.Post("/users", ok)
	r.Get("/health", ok)
	r.Get("/users", ok)
	var out bytes.Buffer
	if err := cli.Run(t.Context(), []string{"route", "list"}, &out, cli.Routes(r)); err != nil {
		t.Fatal(err)
	}
	if want := "GET   /health\nPOST  /users\nGET   /users\n"; out.String() != want {
		t.Errorf("route list =\n%s\nwant\n%s", out.String(), want)
	}
	bad := web.NewRouter(slog.New(slog.DiscardHandler))
	bad.Get("/health", nil)
	if err := cli.Run(t.Context(), []string{"route", "list"}, io.Discard, cli.Routes(bad)); err == nil || !strings.Contains(err.Error(), "GET /health: nil handler") {
		t.Errorf("route list with a bad route = %v, want the route error", err)
	}
}

func TestSchedule(t *testing.T) {
	s := scheduler.New(slog.New(slog.DiscardHandler), scheduler.In(time.FixedZone("UTC+5:45", (5*60+45)*60)))
	noop := func(context.Context) error { return nil }
	s.Daily("report.daily", "09:00", noop)
	s.Every("cache.refresh", 5*time.Minute, noop)
	s.Cron("broken", "x", noop)
	var out bytes.Buffer
	if err := cli.Run(t.Context(), []string{"schedule", "list"}, &out, cli.Schedule(s)); err != nil {
		t.Fatal(err)
	}
	// Next runs are shown in the scheduler's time zone; a task whose setup failed is not listed.
	want := regexp.MustCompile(`^TASK           SCHEDULE     NEXT RUN
report\.daily   daily 09:00  \d{4}-\d\d-\d\d 09:00:00 \+0545
cache\.refresh  every 5m0s   \d{4}-\d\d-\d\d \d\d:\d[05]:00 \+0545
$`)
	if !want.MatchString(out.String()) {
		t.Errorf("schedule list =\n%s", out.String())
	}
	for _, args := range [][]string{{"schedule"}, {"schedule", "list", "x"}, {"schedule", "now"}, {"schedule", "now", "a", "b"}, {"schedule", "later"}} {
		if err := cli.Run(t.Context(), args, io.Discard, cli.Schedule(s)); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("%s = %v, want a usage error", strings.Join(args, " "), err)
		}
	}
}

func TestScheduleNow(t *testing.T) {
	var runs int
	boom := errors.New("boom")
	s := scheduler.New(slog.New(slog.DiscardHandler))
	s.Every("report", time.Hour, func(context.Context) error { runs++; return nil })
	s.Every("failing", time.Hour, func(context.Context) error { return boom })
	var out bytes.Buffer
	if err := cli.Run(t.Context(), []string{"schedule", "now", "report"}, &out, cli.Schedule(s)); err != nil || runs != 1 || out.String() != "task report done\n" {
		t.Errorf("schedule now report = %v, %q after %d runs; want one run and done", err, out.String(), runs)
	}
	if err := cli.Run(t.Context(), []string{"schedule", "now", "failing"}, io.Discard, cli.Schedule(s)); !errors.Is(err, boom) {
		t.Errorf("schedule now failing = %v, want boom", err)
	}
	if err := cli.Run(t.Context(), []string{"schedule", "now", "missing"}, io.Discard, cli.Schedule(s)); err == nil || errors.Is(err, cli.ErrUsage) {
		t.Errorf("schedule now missing = %v, want an error that is not about usage", err)
	}
	// An App named "schedule run" keeps its name next to the schedule command.
	ran := false
	app := cli.Command{Name: "schedule run", Run: func(context.Context, []string, io.Writer) error { ran = true; return nil }}
	if err := cli.Run(t.Context(), []string{"schedule", "run"}, io.Discard, app, cli.Schedule(s)); err != nil || !ran {
		t.Errorf("schedule run = %v, ran %v; want the App command", err, ran)
	}
}

// runner is a module that reports when it starts and runs until it is canceled.
type runner struct {
	id      cluvarc.ModuleID
	started chan<- cluvarc.ModuleID
}

func (r runner) ID() cluvarc.ModuleID { return r.id }

func (r runner) Run(ctx context.Context) error {
	r.started <- r.id
	<-ctx.Done()
	return nil
}

func TestServeAndAppRunUntilCanceled(t *testing.T) {
	started := make(chan cluvarc.ModuleID)
	app, worker := cluvarc.New(), cluvarc.New()
	if err := app.Register(runner{"web", started}); err != nil {
		t.Fatal(err)
	}
	if err := worker.Register(runner{"worker", started}); err != nil {
		t.Fatal(err)
	}
	cmds := []cli.Command{cli.Serve(app), cli.App("queue work", "run queued jobs", worker)}
	for _, tt := range []struct {
		args []string
		want cluvarc.ModuleID
	}{{nil, "web"}, {[]string{"queue", "work"}, "worker"}} {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- cli.Run(ctx, tt.args, io.Discard, cmds...) }()
		if id := <-started; id != tt.want {
			t.Errorf("Run(%q) started %s, want %s", tt.args, id, tt.want)
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run(%q) = %v, want a clean shutdown", tt.args, err)
		}
	}
	for _, args := range [][]string{{"serve", "now"}, {"queue", "work", "now"}} {
		if err := cli.Run(t.Context(), args, io.Discard, cmds...); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("Run(%q) = %v, want a usage error", args, err)
		}
	}
}
