package config_test

import (
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cluion/cluvarc/config"
)

type dbConfig struct {
	Password string `json:"password" env:"DB_PASSWORD"`
}

// appConfig covers each supported field kind: basic types, time.Duration, a TextUnmarshaler and a nested struct.
type appConfig struct {
	Name    string        `json:"name" env:"NAME"`
	Port    int           `json:"port" env:"PORT"`
	Debug   bool          `json:"debug" env:"DEBUG"`
	Timeout time.Duration `json:"-" env:"TIMEOUT"`
	Addr    netip.Addr    `json:"-" env:"ADDR"`
	DB      dbConfig      `json:"db"`
}

func (c *appConfig) Validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	return nil
}

func defaults() appConfig {
	return appConfig{Name: "default", Port: 8080, Timeout: time.Second}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// env builds an Env source from a map instead of the process environment.
func env(vars map[string]string) config.Source {
	return config.Env(func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	})
}

func TestLoadAppliesSourcesInOrder(t *testing.T) {
	file := writeFile(t, "app.json", `{"name":"file","port":9000,"db":{"password":"from-file"}}`)
	dotenv := writeFile(t, ".env", "# dev only\nexport NAME=\"dotenv\"\nPORT=9100\n\nDEBUG='true'\n")
	cfg, err := config.Load(defaults(),
		config.JSONFile(file),
		config.DotEnv(dotenv),
		env(map[string]string{"PORT": "7000", "TIMEOUT": "5s", "ADDR": "10.0.0.1", "DB_PASSWORD": "from-env"}),
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Later sources win: JSON file, then .env, then the environment.
	want := appConfig{
		Name:    "dotenv",
		Port:    7000,
		Debug:   true,
		Timeout: 5 * time.Second,
		Addr:    netip.MustParseAddr("10.0.0.1"),
		DB:      dbConfig{Password: "from-env"},
	}
	if cfg != want {
		t.Fatalf("cfg = %+v, want %+v", cfg, want)
	}
}

func TestLoadKeepsDefaultsWithoutSources(t *testing.T) {
	cfg, err := config.Load(defaults())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg != defaults() {
		t.Fatalf("cfg = %+v, want defaults", cfg)
	}
}

func TestLoadErrors(t *testing.T) {
	// Bad values use the marker s3cr3t so each case also checks that errors never echo the raw value.
	tests := []struct {
		name    string
		sources []config.Source
		want    string
	}{
		{"unknown json field", []config.Source{config.JSONFile(writeFile(t, "a.json", `{"nmae":"x"}`))}, "unknown field"},
		{"trailing json data", []config.Source{config.JSONFile(writeFile(t, "b.json", `{"name":"x"} {}`))}, "unexpected data"},
		{"invalid int", []config.Source{env(map[string]string{"PORT": "s3cr3t"})}, "env PORT: invalid int"},
		{"invalid duration", []config.Source{env(map[string]string{"TIMEOUT": "s3cr3t"})}, "env TIMEOUT: invalid duration"},
		{"invalid text value", []config.Source{env(map[string]string{"ADDR": "s3cr3t"})}, "env ADDR: invalid netip.Addr value"},
		{"validation", []config.Source{env(map[string]string{"PORT": "0"})}, "port must be between"},
		{"invalid dotenv line", []config.Source{config.DotEnv(writeFile(t, ".env", "OK=1\ns3cr3t\n"))}, ":2: expected KEY=VALUE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Load(defaults(), tt.sources...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load error = %v, want containing %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "s3cr3t") {
				t.Fatalf("error leaks the raw value: %v", err)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, src := range []config.Source{config.JSONFile(missing), config.DotEnv(missing)} {
		if _, err := config.Load(defaults(), src); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Load error = %v, want fs.ErrNotExist", err)
		}
	}
}

func TestLoadRejectsUnsupportedEnvType(t *testing.T) {
	type bad struct {
		Hosts []string `env:"HOSTS"`
	}
	if _, err := config.Load(bad{}, env(nil)); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("Load error = %v, want unsupported type even when HOSTS is unset", err)
	}
}

func TestLoadRejectsNonStruct(t *testing.T) {
	if _, err := config.Load(42); err == nil {
		t.Fatal("Load should reject a non-struct config type")
	}
}
