package config

import (
	"fmt"
	"os"
)

type Config struct {
	Addr          string
	Backend       string
	PostgresDSN   string
	MongoURI      string
	MongoDatabase string
}

func Load(backend *string) (Config, error) {
	cfg := Config{
		Addr:          value("HTTP_ADDR", ":8080"),
		Backend:       value("DB_BACKEND", "postgres"),
		PostgresDSN:   os.Getenv("POSTGRES_DSN"),
		MongoURI:      os.Getenv("MONGO_URI"),
		MongoDatabase: value("MONGO_DATABASE", "items"),
	}
	backendSource := "DB_BACKEND"
	if backend != nil {
		cfg.Backend = *backend
		backendSource = "--backend"
	}
	switch cfg.Backend {
	case "postgres":
		if cfg.PostgresDSN == "" {
			return cfg, fmt.Errorf("POSTGRES_DSN is required")
		}
	case "mongodb":
		if cfg.MongoURI == "" {
			return cfg, fmt.Errorf("MONGO_URI is required")
		}
	default:
		return cfg, fmt.Errorf("%s must be postgres or mongodb", backendSource)
	}
	return cfg, nil
}

func value(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
