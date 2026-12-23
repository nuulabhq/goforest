package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/config"
)

type AppConfig struct {
	Port    int           `env:"PORT" default:"8080"`
	Env     string        `env:"ENV" default:"development" validate:"oneof=development staging production"`
	Timeout time.Duration `env:"TIMEOUT" default:"30s"`
	Origins []string      `env:"ORIGINS" default:"http://localhost:3000,http://localhost:5173"`
	Secret  string        `env:"SECRET" required:"true" validate:"min=8"`
}

func TestLoadFromEnvFileAndProcessEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := "PORT=9090\nSECRET=lumberjack-secret\nENV=production\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	t.Setenv("PORT", "7070") // process env takes precedence by default

	cfg, err := config.Load[AppConfig](config.Options{EnvFiles: []string{envPath}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 7070 {
		t.Fatalf("expected process env PORT=7070, got %d", cfg.Port)
	}
	if cfg.Env != "production" || cfg.Secret != "lumberjack-secret" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if cfg.Timeout != 30*time.Second || len(cfg.Origins) != 2 {
		t.Fatalf("unexpected defaults: timeout=%v origins=%v", cfg.Timeout, cfg.Origins)
	}
}

func TestYAMLExpansionRegisterAsAndConditionalModule(t *testing.T) {
	type FullCfg struct {
		Host   string `yaml:"host" env:"HOST" default:"localhost"`
		Port   int    `yaml:"port" env:"PORT" default:"8080"`
		APIURL string `yaml:"api_url" env:"API_URL"`
	}

	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "config.yaml")
	envPath := filepath.Join(dir, ".env")
	_ = os.WriteFile(yamlPath, []byte("host: yaml.forest.dev\nport: 9100\n"), 0o600)
	_ = os.WriteFile(envPath, []byte("BASE_HOST=https://api.forest.dev\nAPI_URL=${BASE_HOST}/${API_VER:-v2}\n"), 0o600)

	cfg, err := config.Load[FullCfg](config.Options{
		Files:    []string{yamlPath},
		EnvFiles: []string{envPath},
	})
	if err != nil {
		t.Fatalf("Load YAML+env: %v", err)
	}
	if cfg.Host != "yaml.forest.dev" || cfg.Port != 9100 {
		t.Fatalf("expected YAML values preserved, got %+v", cfg)
	}
	if cfg.APIURL != "https://api.forest.dev/v2" {
		t.Fatalf("expected ${VAR} expansion with fallback default, got %q", cfg.APIURL)
	}

	// ConditionalModule loads only when env matches
	t.Setenv("ENABLE_FEATURE_X", "true")
	if mod := config.ConditionalModule("ENABLE_FEATURE_X", "", config.RegisterAs[FullCfg]("fx")); mod == nil {
		t.Fatalf("expected ConditionalModule enabled when env=true")
	}
	if mod := config.ConditionalModule("ENABLE_FEATURE_MISSING", "1", config.RegisterAs[FullCfg]("fx")); mod != nil {
		t.Fatalf("expected ConditionalModule nil when env missing")
	}
}
