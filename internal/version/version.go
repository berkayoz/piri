// Package version holds the piri build version.
package version

// Version is overridden at build time with -ldflags "-X piri.dev/piri/internal/version.Version=...".
var Version = "0.1.0-dev"
