// Package auth logs the CLI in to Funky Cloud as a user: a browser login
// that leaves a long-lived CLI credential on this machine, traded for
// short-lived access tokens as commands need them.
package auth

import (
	"os"
	"strings"
)

// Endpoints are the Funky Cloud services the CLI talks to.
type Endpoints struct {
	// API serves /v1/* (agent configs, tasks, sessions).
	API string
	// Console serves /console/v1/* (login, CLI sessions).
	Console string
	// Platform is the web app whose /cli/authorize page approves a login.
	Platform string
}

const (
	DefaultAPIURL     = "https://api.funky.dev"
	DefaultConsoleURL = "https://console.funky.dev"
)

// EndpointsFromEnv reads FUNKY_API_URL, FUNKY_CONSOLE_URL and
// FUNKY_PLATFORM_URL, for developing against non-production services.
func EndpointsFromEnv() Endpoints {
	api := envOr("FUNKY_API_URL", DefaultAPIURL)
	// A local development server can serve all three paths.
	consoleURL := DefaultConsoleURL
	if api != DefaultAPIURL {
		consoleURL = api
	}
	consoleURL = envOr("FUNKY_CONSOLE_URL", consoleURL)
	return Endpoints{
		API:      api,
		Console:  consoleURL,
		Platform: envOr("FUNKY_PLATFORM_URL", consoleURL),
	}
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return strings.TrimRight(v, "/")
	}
	return fallback
}
