package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cluion/cluvarc/config"
)

type secretConfig struct {
	Name     string        `json:"name" env:"NAME"`
	Password config.Secret `json:"password" env:"PASSWORD"`
}

func TestSecretIsNeverPrinted(t *testing.T) {
	cfg := secretConfig{Name: "app", Password: "hunter2"}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("loaded", "config", cfg, "password", cfg.Password)
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{
		"%v":  fmt.Sprintf("%v", cfg),
		"%+v": fmt.Sprintf("%+v", cfg),
		"%#v": fmt.Sprintf("%#v", cfg),
		//lint:ignore S1025 the test checks the %s verb itself.
		"%s":   fmt.Sprintf("%s", cfg.Password),
		"%q":   fmt.Sprintf("%q", cfg.Password),
		"slog": logs.String(),
		"json": string(b),
	}
	for name, out := range outputs {
		if strings.Contains(out, "hunter2") || !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%s output = %s; want the secret redacted", name, out)
		}
	}
	if cfg.Password.Reveal() != "hunter2" {
		t.Fatal("Reveal should return the value")
	}
	if fmt.Sprint(config.Secret("")) != "" {
		t.Fatal("an empty secret should print as empty")
	}
}

func TestSecretLoadsFromEveryStringSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"name":"app","password":"from-file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(secretConfig{}, config.JSONFile(path))
	if err != nil || cfg.Password.Reveal() != "from-file" {
		t.Fatalf("JSONFile: %+v, %v", cfg, err)
	}
	env := map[string]string{"PASSWORD": "from-env"}
	cfg, err = config.Load(secretConfig{}, config.Env(func(k string) (string, bool) { v, ok := env[k]; return v, ok }))
	if err != nil || cfg.Password.Reveal() != "from-env" {
		t.Fatalf("Env: %+v, %v", cfg, err)
	}
}
