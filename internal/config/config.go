// Package config validates Go process configuration without exposing values.
package config

import (
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Address            string
	DatabaseURL        string
	IOTimeout          time.Duration
	ShutdownTimeout    time.Duration
	MaxConnections     int32
	RequireSchema      bool
	AllowedOrigins     []string
	TrustedProxies     string
	ManagerSecret      string
	PublicSiteURL      string
	SEOIndexingEnabled bool

	// NCBA Bank & M-Pesa provider configuration
	NCBABaseURL         string
	NCBAUsername        string
	NCBAPassword        string
	NCBAPayBillNo       string
	NCBAAccountNo       string
	NCBAIPNUsername     string
	NCBAIPNPassword     string
	NCBAIPNSecretKey    string
	MpesaCallbackSecret string

	// RabbitMQ messaging configuration
	RabbitMQURL string

	// Kafka analytics streaming configuration
	KafkaBrokers       []string
	KafkaTopic         string
	KafkaConsumerGroup string
	KafkaRetentionMs   int64
	KafkaTLS           bool
	KafkaSASLMechanism string
	KafkaSASLUsername  string
	KafkaSASLPassword  string

	// Redis caching & rate limiting configuration
	RedisURL string

	// Google OIDC & Identity configuration
	GoogleClientID      string
	GoogleClientSecret  string
	GoogleRedirectURL   string
	BootstrapOwnerEmail string
	LocalDev            bool

	// Background worker telemetry configuration
	WorkerMetricsAddr string
}

// Load uses separate GO_ settings so the legacy backend remains independent.
func Load(get func(string) string) (Config, error) {
	c := Config{Address: "127.0.0.1:5001", WorkerMetricsAddr: "127.0.0.1:5002", IOTimeout: 5 * time.Second, ShutdownTimeout: 10 * time.Second, MaxConnections: 4}
	c.PublicSiteURL = strings.TrimRight(strings.TrimSpace(get("GO_PUBLIC_SITE_URL")), "/")
	if c.PublicSiteURL != "" {
		u, err := url.Parse(c.PublicSiteURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return Config{}, errors.New("GO_PUBLIC_SITE_URL must be an HTTPS origin")
		}
	}
	if v := get("GO_SEO_INDEXING_ENABLED"); v != "" {
		if v != "true" && v != "false" {
			return Config{}, errors.New("GO_SEO_INDEXING_ENABLED must be true or false")
		}
		c.SEOIndexingEnabled = v == "true"
	}
	if c.SEOIndexingEnabled && c.PublicSiteURL == "" {
		return Config{}, errors.New("SEO indexing requires GO_PUBLIC_SITE_URL")
	}
	if v := get("GO_HTTP_ADDR"); v != "" {
		c.Address = v
	}
	host, port, err := net.SplitHostPort(c.Address)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 1 || n > 65535 || (host != "localhost" && net.ParseIP(host) == nil) {
		return Config{}, errors.New("GO_HTTP_ADDR must contain an IP or localhost and a valid port")
	}

	if v := get("GO_WORKER_METRICS_ADDR"); v != "" {
		c.WorkerMetricsAddr = v
	}
	wHost, wPort, wErr := net.SplitHostPort(c.WorkerMetricsAddr)
	wN, wPortErr := strconv.Atoi(wPort)
	if wErr != nil || wPortErr != nil || wN < 0 || wN > 65535 || (wHost != "localhost" && net.ParseIP(wHost) == nil) {
		return Config{}, errors.New("GO_WORKER_METRICS_ADDR must contain an IP or localhost and a valid port")
	}
	for _, entry := range []struct {
		key    string
		target *time.Duration
	}{{"GO_IO_TIMEOUT", &c.IOTimeout}, {"GO_SHUTDOWN_TIMEOUT", &c.ShutdownTimeout}} {
		if v := get(entry.key); v != "" {
			d, e := time.ParseDuration(v)
			if e != nil || d < time.Millisecond || d > time.Minute {
				return Config{}, errors.New(entry.key + " must be between 1ms and 1m")
			}
			*entry.target = d
		}
	}
	if v := get("GO_DB_MAX_CONNECTIONS"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 || n > 32 {
			return Config{}, errors.New("GO_DB_MAX_CONNECTIONS must be between 1 and 32")
		}
		c.MaxConnections = int32(n)
	}
	c.DatabaseURL = get("GO_DATABASE_URL")
	if path := get("GO_DATABASE_URL_FILE"); path != "" {
		if c.DatabaseURL != "" {
			return Config{}, errors.New("set only one of GO_DATABASE_URL and GO_DATABASE_URL_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_DATABASE_URL_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_DATABASE_URL_FILE could not be read")
		}
		c.DatabaseURL = strings.TrimSpace(string(data))
		if c.DatabaseURL == "" {
			return Config{}, errors.New("GO_DATABASE_URL_FILE is empty")
		}
	}
	if v := get("GO_REQUIRE_SCHEMA"); v != "" {
		if v != "true" && v != "false" {
			return Config{}, errors.New("GO_REQUIRE_SCHEMA must be true or false")
		}
		c.RequireSchema = v == "true"
	}
	if c.RequireSchema && c.DatabaseURL == "" {
		return Config{}, errors.New("GO_REQUIRE_SCHEMA requires database configuration")
	}
	if v := get("GO_ALLOWED_ORIGINS"); v != "" {
		for _, o := range strings.Split(v, ",") {
			if s := strings.TrimSpace(o); s != "" {
				c.AllowedOrigins = append(c.AllowedOrigins, s)
			}
		}
	}
	c.TrustedProxies = strings.TrimSpace(get("GO_TRUSTED_PROXIES"))
	c.ManagerSecret = strings.TrimSpace(get("GO_MANAGER_SECRET"))
	if path := get("GO_MANAGER_SECRET_FILE"); path != "" {
		if c.ManagerSecret != "" {
			return Config{}, errors.New("set only one of GO_MANAGER_SECRET and GO_MANAGER_SECRET_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_MANAGER_SECRET_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_MANAGER_SECRET_FILE could not be read")
		}
		c.ManagerSecret = strings.TrimSpace(string(data))
		if c.ManagerSecret == "" {
			return Config{}, errors.New("GO_MANAGER_SECRET_FILE is empty")
		}
	}

	c.NCBABaseURL = strings.TrimSpace(get("GO_NCBA_BASE_URL"))
	if c.NCBABaseURL == "" {
		c.NCBABaseURL = "https://c2bapis.ncbagroup.com"
	}
	c.NCBAUsername = strings.TrimSpace(get("GO_NCBA_USERNAME"))
	c.NCBAPassword = strings.TrimSpace(get("GO_NCBA_PASSWORD"))
	c.NCBAPayBillNo = strings.TrimSpace(get("GO_NCBA_PAYBILL"))
	if c.NCBAPayBillNo == "" {
		c.NCBAPayBillNo = "880100"
	}
	c.NCBAAccountNo = strings.TrimSpace(get("GO_NCBA_ACCOUNT_NO"))
	c.NCBAIPNUsername = strings.TrimSpace(get("GO_NCBA_IPN_USERNAME"))
	c.NCBAIPNPassword = strings.TrimSpace(get("GO_NCBA_IPN_PASSWORD"))
	c.NCBAIPNSecretKey = strings.TrimSpace(get("GO_NCBA_IPN_SECRET"))
	if path := get("GO_NCBA_IPN_SECRET_FILE"); path != "" {
		if c.NCBAIPNSecretKey != "" {
			return Config{}, errors.New("set only one of GO_NCBA_IPN_SECRET and GO_NCBA_IPN_SECRET_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_NCBA_IPN_SECRET_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_NCBA_IPN_SECRET_FILE could not be read")
		}
		c.NCBAIPNSecretKey = strings.TrimSpace(string(data))
	}

	c.MpesaCallbackSecret = strings.TrimSpace(get("GO_MPESA_CALLBACK_SECRET"))
	if c.MpesaCallbackSecret == "" {
		c.MpesaCallbackSecret = strings.TrimSpace(get("MPESA_CALLBACK_SECRET"))
	}
	if path := get("GO_MPESA_CALLBACK_SECRET_FILE"); path != "" {
		if c.MpesaCallbackSecret != "" {
			return Config{}, errors.New("set only one of GO_MPESA_CALLBACK_SECRET and GO_MPESA_CALLBACK_SECRET_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_MPESA_CALLBACK_SECRET_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_MPESA_CALLBACK_SECRET_FILE could not be read")
		}
		c.MpesaCallbackSecret = strings.TrimSpace(string(data))
	}

	c.RabbitMQURL = strings.TrimSpace(get("GO_RABBITMQ_URL"))
	if path := get("GO_RABBITMQ_URL_FILE"); path != "" {
		if c.RabbitMQURL != "" {
			return Config{}, errors.New("set only one of GO_RABBITMQ_URL and GO_RABBITMQ_URL_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_RABBITMQ_URL_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_RABBITMQ_URL_FILE could not be read")
		}
		c.RabbitMQURL = strings.TrimSpace(string(data))
	}

	if v := strings.TrimSpace(get("GO_KAFKA_BROKERS")); v != "" {
		for _, b := range strings.Split(v, ",") {
			if s := strings.TrimSpace(b); s != "" {
				c.KafkaBrokers = append(c.KafkaBrokers, s)
			}
		}
	}
	c.KafkaTopic = strings.TrimSpace(get("GO_KAFKA_TOPIC"))
	if c.KafkaTopic == "" {
		c.KafkaTopic = "bliss.analytics.events.v1"
	}
	c.KafkaConsumerGroup = strings.TrimSpace(get("GO_KAFKA_CONSUMER_GROUP"))
	if c.KafkaConsumerGroup == "" {
		c.KafkaConsumerGroup = "bliss-analytics-consumer"
	}
	c.KafkaRetentionMs = 90 * 24 * 60 * 60 * 1000
	if v := strings.TrimSpace(get("GO_KAFKA_RETENTION_MS")); v != "" {
		ms, e := strconv.ParseInt(v, 10, 64)
		if e != nil || ms < 60000 {
			return Config{}, errors.New("GO_KAFKA_RETENTION_MS must be an integer >= 60000")
		}
		c.KafkaRetentionMs = ms
	}
	if v := strings.TrimSpace(get("GO_KAFKA_TLS")); v != "" {
		if v != "true" && v != "false" {
			return Config{}, errors.New("GO_KAFKA_TLS must be true or false")
		}
		c.KafkaTLS = v == "true"
	}
	c.KafkaSASLMechanism = strings.ToLower(strings.TrimSpace(get("GO_KAFKA_SASL_MECHANISM")))
	c.KafkaSASLUsername = strings.TrimSpace(get("GO_KAFKA_SASL_USERNAME"))
	c.KafkaSASLPassword = strings.TrimSpace(get("GO_KAFKA_SASL_PASSWORD"))
	if path := get("GO_KAFKA_SASL_PASSWORD_FILE"); path != "" {
		if c.KafkaSASLPassword != "" {
			return Config{}, errors.New("set only one of GO_KAFKA_SASL_PASSWORD and GO_KAFKA_SASL_PASSWORD_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_KAFKA_SASL_PASSWORD_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_KAFKA_SASL_PASSWORD_FILE could not be read")
		}
		c.KafkaSASLPassword = strings.TrimSpace(string(data))
	}
	if c.KafkaSASLMechanism != "" {
		switch c.KafkaSASLMechanism {
		case "plain", "scram-sha-256", "scram-sha-512":
		default:
			return Config{}, errors.New("GO_KAFKA_SASL_MECHANISM must be plain, scram-sha-256, or scram-sha-512")
		}
		if c.KafkaSASLUsername == "" || c.KafkaSASLPassword == "" {
			return Config{}, errors.New("GO_KAFKA_SASL_USERNAME and GO_KAFKA_SASL_PASSWORD are required when GO_KAFKA_SASL_MECHANISM is set")
		}
	}

	c.RedisURL = strings.TrimSpace(get("GO_REDIS_URL"))
	if path := get("GO_REDIS_URL_FILE"); path != "" {
		if c.RedisURL != "" {
			return Config{}, errors.New("set only one of GO_REDIS_URL and GO_REDIS_URL_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_REDIS_URL_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_REDIS_URL_FILE could not be read")
		}
		c.RedisURL = strings.TrimSpace(string(data))
		if c.RedisURL == "" {
			return Config{}, errors.New("GO_REDIS_URL_FILE is empty")
		}
	}
	if c.RedisURL != "" {
		u, e := url.Parse(c.RedisURL)
		if e != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Host == "" {
			return Config{}, errors.New("GO_REDIS_URL must be a valid redis:// or rediss:// URL")
		}
	}

	c.GoogleClientID = strings.TrimSpace(get("GO_GOOGLE_CLIENT_ID"))
	if path := get("GO_GOOGLE_CLIENT_ID_FILE"); path != "" {
		if c.GoogleClientID != "" {
			return Config{}, errors.New("set only one of GO_GOOGLE_CLIENT_ID and GO_GOOGLE_CLIENT_ID_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_GOOGLE_CLIENT_ID_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_GOOGLE_CLIENT_ID_FILE could not be read")
		}
		c.GoogleClientID = strings.TrimSpace(string(data))
	}

	c.LocalDev = strings.TrimSpace(get("BLISS_LOCAL_DEV")) == "1"
	if c.GoogleClientID == "mock" && !c.LocalDev {
		return Config{}, errors.New("GO_GOOGLE_CLIENT_ID=mock requires BLISS_LOCAL_DEV=1")
	}

	c.GoogleClientSecret = strings.TrimSpace(get("GO_GOOGLE_CLIENT_SECRET"))
	if path := get("GO_GOOGLE_CLIENT_SECRET_FILE"); path != "" {
		if c.GoogleClientSecret != "" {
			return Config{}, errors.New("set only one of GO_GOOGLE_CLIENT_SECRET and GO_GOOGLE_CLIENT_SECRET_FILE")
		}
		file, e := os.Open(path)
		if e != nil {
			return Config{}, errors.New("GO_GOOGLE_CLIENT_SECRET_FILE could not be read")
		}
		data, e := io.ReadAll(io.LimitReader(file, 8193))
		_ = file.Close()
		if e != nil || len(data) > 8192 {
			return Config{}, errors.New("GO_GOOGLE_CLIENT_SECRET_FILE could not be read")
		}
		c.GoogleClientSecret = strings.TrimSpace(string(data))
	}

	c.GoogleRedirectURL = strings.TrimSpace(get("GO_GOOGLE_REDIRECT_URL"))
	c.BootstrapOwnerEmail = strings.TrimSpace(get("GO_BOOTSTRAP_OWNER_EMAIL"))
	if c.BootstrapOwnerEmail == "" {
		c.BootstrapOwnerEmail = strings.TrimSpace(get("BLISS_BOOTSTRAP_OWNER_EMAIL"))
	}

	if c.DatabaseURL != "" {
		u, e := url.Parse(c.DatabaseURL)
		if e != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), "% /\\") || (net.ParseIP(u.Hostname()) == nil && !regexp.MustCompile(`^[a-zA-Z0-9.-]+$`).MatchString(u.Hostname())) || u.Path == "" || u.Path == "/" {
			return Config{}, errors.New("GO_DATABASE_URL must be a PostgreSQL URL with a host and database")
		}
	}
	return c, nil
}
