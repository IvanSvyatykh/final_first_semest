package config

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const validatorPassword = "val1dat0r"

type Config struct {
	HTTP     HTTP
	Postgres Postgres
	Import   Import
	Log      Log
}

type HTTP struct {
	Host                                             string
	Port                                             int
	ReadHeader, Read, Write, Idle, Request, Shutdown time.Duration
}

func (h HTTP) Address() string { return net.JoinHostPort(h.Host, strconv.Itoa(h.Port)) }

type Postgres struct {
	Host, User, Password, Database, SSLMode string
	Port, MaxOpen, MaxIdle                  int
	Connect, Startup, MaxLifetime, IdleTime time.Duration
}

type Import struct {
	BodyBytes, ArchiveBytes, ExpandedBytes int64
	Entries, Records                       int
}

type Log struct {
	Level  slog.Level
	Format string
}

func Load() (Config, error) {
	fileName := os.Getenv("ENV_FILE")
	required := fileName != ""
	if !required {
		fileName = ".env"
	}
	file, err := readEnvFile(fileName)
	if err != nil && (required || !errors.Is(err, os.ErrNotExist)) {
		return Config{}, fmt.Errorf("load environment file: %w", err)
	}
	values := values{file: file}
	cfg := Config{
		HTTP: HTTP{
			Host:       values.text("HTTP_HOST", ""),
			Port:       int(values.integer("HTTP_PORT", 8080, 1, 65535)),
			ReadHeader: values.duration("HTTP_READ_HEADER_TIMEOUT", 5*time.Second, false),
			Read:       values.duration("HTTP_READ_TIMEOUT", 60*time.Second, false),
			Write:      values.duration("HTTP_WRITE_TIMEOUT", 120*time.Second, false),
			Idle:       values.duration("HTTP_IDLE_TIMEOUT", 60*time.Second, false),
			Request:    values.duration("HTTP_REQUEST_TIMEOUT", 90*time.Second, false),
			Shutdown:   values.duration("HTTP_SHUTDOWN_TIMEOUT", 10*time.Second, false),
		},
		Postgres: Postgres{
			Host:        values.text("POSTGRES_HOST", "localhost"),
			Port:        int(values.integer("POSTGRES_PORT", 5432, 1, 65535)),
			User:        values.text("POSTGRES_USER", "validator"),
			Password:    values.text("POSTGRES_PASSWORD", validatorPassword),
			Database:    values.text("POSTGRES_DB", "project-sem-1"),
			SSLMode:     values.text("POSTGRES_SSLMODE", "disable"),
			MaxOpen:     int(values.integer("POSTGRES_MAX_OPEN_CONNS", 10, 1, math.MaxInt32)),
			MaxIdle:     int(values.integer("POSTGRES_MAX_IDLE_CONNS", 2, 0, math.MaxInt32)),
			Connect:     values.duration("POSTGRES_CONNECT_TIMEOUT", 5*time.Second, false),
			Startup:     values.duration("POSTGRES_STARTUP_TIMEOUT", 30*time.Second, false),
			MaxLifetime: values.duration("POSTGRES_CONN_MAX_LIFETIME", 0, true),
			IdleTime:    values.duration("POSTGRES_CONN_MAX_IDLE_TIME", 0, true),
		},
		Import: Import{
			BodyBytes:     values.integer("IMPORT_MAX_BODY_BYTES", 17<<20, 1, math.MaxInt64-1),
			ArchiveBytes:  values.integer("IMPORT_MAX_ARCHIVE_BYTES", 16<<20, 1, math.MaxInt64-1),
			ExpandedBytes: values.integer("IMPORT_MAX_EXPANDED_BYTES", 64<<20, 1, math.MaxInt64-1),
			Entries:       int(values.integer("IMPORT_MAX_ENTRIES", 256, 1, math.MaxInt32)),
			Records:       int(values.integer("IMPORT_MAX_RECORDS", 50_000, 1, math.MaxInt32)),
		},
		Log: Log{Format: values.text("LOG_FORMAT", "text")},
	}
	if err := cfg.Log.Level.UnmarshalText([]byte(values.text("LOG_LEVEL", "info"))); err != nil {
		values.errors = append(values.errors, errors.New("LOG_LEVEL must be a slog level"))
	}
	if err := errors.Join(values.errors...); err != nil {
		return Config{}, err
	}
	return cfg, cfg.validate()
}

func (cfg Config) validate() error {
	switch {
	case (cfg.HTTP.Host != "" && !validHost(cfg.HTTP.Host)) || !validHost(cfg.Postgres.Host):
		return errors.New("HTTP_HOST or POSTGRES_HOST must be an address without a port")
	case strings.TrimSpace(cfg.Postgres.User) == "" || strings.TrimSpace(cfg.Postgres.Database) == "":
		return errors.New("POSTGRES_USER and POSTGRES_DB cannot be empty")
	case cfg.Postgres.Password == "" || strings.ContainsAny(cfg.Postgres.Password, "\r\n"):
		return errors.New("POSTGRES_PASSWORD must be a nonempty single line")
	case cfg.Postgres.MaxIdle > cfg.Postgres.MaxOpen:
		return errors.New("POSTGRES_MAX_IDLE_CONNS cannot exceed POSTGRES_MAX_OPEN_CONNS")
	case cfg.Postgres.Connect%time.Second != 0:
		return errors.New("POSTGRES_CONNECT_TIMEOUT must use whole seconds")
	case cfg.Import.ArchiveBytes > cfg.Import.BodyBytes:
		return errors.New("IMPORT_MAX_ARCHIVE_BYTES cannot exceed IMPORT_MAX_BODY_BYTES")
	case cfg.Log.Format != "text" && cfg.Log.Format != "json":
		return errors.New("LOG_FORMAT must be text or json")
	}
	switch cfg.Postgres.SSLMode {
	case "disable", "require", "verify-ca", "verify-full":
		return nil
	default:
		return errors.New("POSTGRES_SSLMODE is unsupported")
	}
}

func validHost(host string) bool {
	return net.ParseIP(host) != nil || (host != "" && !strings.ContainsAny(host, ":/\\[] \t\r\n"))
}

type values struct {
	file   map[string]string
	errors []error
}

func (v *values) text(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	if value, ok := v.file[key]; ok {
		return value
	}
	return fallback
}

func (v *values) integer(key string, fallback, min, max int64) int64 {
	value, err := strconv.ParseInt(v.text(key, strconv.FormatInt(fallback, 10)), 10, 64)
	if err != nil || value < min || value > max {
		v.errors = append(v.errors, fmt.Errorf("%s must be an integer between %d and %d", key, min, max))
	}
	return value
}

func (v *values) duration(key string, fallback time.Duration, allowZero bool) time.Duration {
	value, err := time.ParseDuration(v.text(key, fallback.String()))
	if err != nil || value < 0 || (!allowZero && value == 0) {
		v.errors = append(v.errors, fmt.Errorf("%s must be a valid duration", key))
	}
	return value
}

var envKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func readEnvFile(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	settings := make(map[string]string)
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		value := scanner.Text()
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(value, "=")
		key = strings.TrimSpace(key)
		if !ok || !envKey.MatchString(key) {
			return nil, fmt.Errorf("expected KEY=value on line %d", line)
		}
		settings[key] = value
	}
	return settings, scanner.Err()
}
