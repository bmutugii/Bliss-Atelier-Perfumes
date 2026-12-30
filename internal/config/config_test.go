package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileDatabaseConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-url")
	if err := os.WriteFile(path, []byte("postgres://runtime:SENTINEL_SECRET@db:5432/bliss_dev?sslmode=disable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"GO_DATABASE_URL_FILE": path, "GO_REQUIRE_SCHEMA": "true"}
	get := func(key string) string { return values[key] }
	cfg, err := Load(get)
	if err != nil || !cfg.RequireSchema || !strings.Contains(cfg.DatabaseURL, "SENTINEL_SECRET") {
		t.Fatal("file config failed")
	}
	values["GO_DATABASE_URL"] = "postgres://other:OTHER_SECRET@db/db"
	if _, err = Load(get); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatal("conflicting settings not rejected safely")
	}
	delete(values, "GO_DATABASE_URL")
	values["GO_DATABASE_URL_FILE"] = path + "-missing"
	if _, err = Load(get); err == nil || strings.Contains(err.Error(), path) {
		t.Fatal("file error not sanitized")
	}
	delete(values, "GO_DATABASE_URL_FILE")
	if _, err = Load(get); err == nil {
		t.Fatal("schema requirement without database accepted")
	}
}

func TestInvalidSettings(t *testing.T) {
	for key, values := range map[string][]string{
		"GO_HTTP_ADDR":          {"secret", "localhost:0", "localhost:70000"},
		"GO_IO_TIMEOUT":         {"secret", "0s", "2m"},
		"GO_SHUTDOWN_TIMEOUT":   {"-1s"},
		"GO_DB_MAX_CONNECTIONS": {"0", "33", "secret"},
		"GO_DATABASE_URL":       {"secret", "https://example.com/db", "postgres://localhost/"},
	} {
		for _, value := range values {
			t.Run(key+value, func(t *testing.T) {
				_, err := Load(func(k string) string {
					if k == key {
						return value
					}
					return ""
				})
				if err == nil {
					t.Fatal("invalid config accepted")
				}
			})
		}
	}
}

func TestDefaults(t *testing.T) {
	c, err := Load(func(string) string { return "" })
	if err != nil || c.Address != "127.0.0.1:8080" || c.MaxConnections != 4 || c.ManagerSecret != "" {
		t.Fatalf("unexpected defaults: %+v %v", c, err)
	}
}

func TestManagerSecretConfiguration(t *testing.T) {
	// 1. Direct env variable
	c, err := Load(func(k string) string {
		if k == "GO_MANAGER_SECRET" {
			return "my-test-manager-secret"
		}
		return ""
	})
	if err != nil || c.ManagerSecret != "my-test-manager-secret" {
		t.Fatalf("expected manager secret from env, got %s (err: %v)", c.ManagerSecret, err)
	}

	// 2. Secret file
	path := filepath.Join(t.TempDir(), "mgr-secret")
	if err := os.WriteFile(path, []byte("file-mgr-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(func(k string) string {
		if k == "GO_MANAGER_SECRET_FILE" {
			return path
		}
		return ""
	})
	if err != nil || c.ManagerSecret != "file-mgr-secret" {
		t.Fatalf("expected manager secret from file, got %s (err: %v)", c.ManagerSecret, err)
	}

	// 3. Conflict rejection
	_, err = Load(func(k string) string {
		if k == "GO_MANAGER_SECRET" {
			return "sec1"
		}
		if k == "GO_MANAGER_SECRET_FILE" {
			return path
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected conflict error when both secret and file provided")
	}
}

func TestGoogleOIDCConfiguration(t *testing.T) {
	c, err := Load(func(k string) string {
		switch k {
		case "GO_GOOGLE_CLIENT_ID":
			return "test-client-id.apps.googleusercontent.com"
		case "GO_GOOGLE_CLIENT_SECRET":
			return "test-client-secret"
		case "GO_GOOGLE_REDIRECT_URL":
			return "http://localhost:5001/api/auth/google/callback"
		case "BLISS_BOOTSTRAP_OWNER_EMAIL":
			return "owner@blissatelier.com"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.GoogleClientID != "test-client-id.apps.googleusercontent.com" {
		t.Errorf("unexpected client id: %s", c.GoogleClientID)
	}
	if c.GoogleClientSecret != "test-client-secret" {
		t.Errorf("unexpected client secret: %s", c.GoogleClientSecret)
	}
	if c.GoogleRedirectURL != "http://localhost:5001/api/auth/google/callback" {
		t.Errorf("unexpected redirect url: %s", c.GoogleRedirectURL)
	}
	if c.BootstrapOwnerEmail != "owner@blissatelier.com" {
		t.Errorf("unexpected bootstrap owner email: %s", c.BootstrapOwnerEmail)
	}
}

func TestMockGoogleClientIDRequiresLocalDev(t *testing.T) {
	if _, err := Load(func(k string) string {
		if k == "GO_GOOGLE_CLIENT_ID" {
			return "mock"
		}
		return ""
	}); err == nil {
		t.Fatal("expected GO_GOOGLE_CLIENT_ID=mock without BLISS_LOCAL_DEV=1 to fail")
	}

	cfg, err := Load(func(k string) string {
		switch k {
		case "GO_GOOGLE_CLIENT_ID":
			return "mock"
		case "BLISS_LOCAL_DEV":
			return "1"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("expected mock client ID with BLISS_LOCAL_DEV=1 to succeed, got: %v", err)
	}
	if !cfg.LocalDev || cfg.GoogleClientID != "mock" {
		t.Fatalf("unexpected config: LocalDev=%v GoogleClientID=%q", cfg.LocalDev, cfg.GoogleClientID)
	}
}

func TestSEOConfiguration(t *testing.T) {
	tests := []struct {
		name      string
		site      string
		indexing  string
		wantError bool
	}{
		{"defaults", "", "", false},
		{"valid production", "https://example.com", "true", false},
		{"disabled indexing", "https://example.com", "false", false},
		{"missing domain", "", "true", true},
		{"insecure URL", "http://example.com", "true", true},
		{"invalid URL", "invalid", "true", true},
		{"URL with path", "https://example.com/shop", "true", true},
		{"URL with credentials", "https://user:pass@example.com", "true", true},
		{"URL with query", "https://example.com?q=1", "true", true},
		{"invalid toggle", "https://example.com", "yes", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := map[string]string{
				"GO_PUBLIC_SITE_URL":      tt.site,
				"GO_SEO_INDEXING_ENABLED": tt.indexing,
			}
			cfg, err := Load(func(k string) string {
				return values[k]
			})
			if (err != nil) != tt.wantError {
				t.Fatalf("unexpected error: %v", err)
			}
			if err == nil {
				if cfg.PublicSiteURL != tt.site || cfg.SEOIndexingEnabled != (tt.indexing == "true") {
					t.Fatal("unexpected SEO configuration")
				}
			}
		})
	}
}

func TestSMTPRequiresPublicSiteURL(t *testing.T) {
	if _, err := Load(func(k string) string {
		if k == "GO_SMTP_HOST" {
			return "smtp.example.com"
		}
		return ""
	}); err == nil {
		t.Fatal("expected GO_SMTP_HOST without GO_PUBLIC_SITE_URL to fail")
	}
	cfg, err := Load(func(k string) string {
		switch k {
		case "GO_SMTP_HOST":
			return "smtp.example.com"
		case "GO_PUBLIC_SITE_URL":
			return "https://shop.example.com"
		default:
			return ""
		}
	})
	if err != nil || cfg.SMTPHost != "smtp.example.com" || cfg.PublicSiteURL != "https://shop.example.com" {
		t.Fatalf("expected valid SMTP config with public site URL, got cfg=%+v err=%v", cfg, err)
	}
}
