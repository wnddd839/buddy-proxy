package config_test

import (
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
)

func clearWireEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CODEBUDDY_WIRE_PROFILE",
		"CODEBUDDY_WIRE_PLATFORM",
		"CODEBUDDY_WIRE_PRIVATE_DATA_MODE",
		"CODEBUDDY_WIRE_GZIP",
		"CODEBUDDY_WIRE_STAINLESS_TIMEOUT",
		"CODEBUDDY_WIRE_GROWTH_EVENT",
		"CODEBUDDY_WIRE_HTTP2",
		"CODEBUDDY_WIRE_PROMPT_CACHE_KEY",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadWireProfileDefaultLegacy(t *testing.T) {
	isolateConfigEnv(t)
	clearWireEnv(t)
	cfg := config.Load()
	if cfg.WireProfile != config.WireProfileLegacy {
		t.Fatalf("WireProfile=%q want legacy", cfg.WireProfile)
	}
	if cfg.WirePlatform != config.WirePlatformMacOSARM64 {
		t.Fatalf("WirePlatform=%q", cfg.WirePlatform)
	}
	if cfg.WirePrivateDataMode != config.WirePrivateDataTrue {
		t.Fatalf("WirePrivateDataMode=%q", cfg.WirePrivateDataMode)
	}
	if cfg.WireGzipDisabled {
		t.Fatal("gzip must be enabled by default")
	}
	if cfg.WireHTTP2Disabled {
		t.Fatal("http2 must stay enabled by default")
	}
	if cfg.WireEmitStainlessTimeout || cfg.WireGrowthEvent || cfg.WirePromptCacheKeyPassthrough {
		t.Fatalf("optional wire switches must default off: %+v", cfg)
	}
}

func TestLoadWireProfileEnv(t *testing.T) {
	isolateConfigEnv(t)
	clearWireEnv(t)
	t.Setenv("CODEBUDDY_WIRE_PROFILE", "  WorkBuddy-CLI  ")
	t.Setenv("CODEBUDDY_WIRE_PLATFORM", "windows-x64")
	t.Setenv("CODEBUDDY_WIRE_PRIVATE_DATA_MODE", "official")
	t.Setenv("CODEBUDDY_WIRE_GZIP", "false")
	t.Setenv("CODEBUDDY_WIRE_HTTP2", "0")
	t.Setenv("CODEBUDDY_WIRE_STAINLESS_TIMEOUT", "1")
	t.Setenv("CODEBUDDY_WIRE_GROWTH_EVENT", "true")
	t.Setenv("CODEBUDDY_WIRE_PROMPT_CACHE_KEY", "yes")
	cfg := config.Load()
	if cfg.WireProfile != config.WireProfileWorkBuddyCLI {
		t.Fatalf("WireProfile=%q", cfg.WireProfile)
	}
	if cfg.WirePlatform != config.WirePlatformWindowsX64 {
		t.Fatalf("WirePlatform=%q", cfg.WirePlatform)
	}
	if cfg.WirePrivateDataMode != config.WirePrivateDataOfficial {
		t.Fatalf("WirePrivateDataMode=%q", cfg.WirePrivateDataMode)
	}
	if !cfg.WireGzipDisabled || !cfg.WireHTTP2Disabled {
		t.Fatalf("gzip/http2 disabled flags not parsed: %+v", cfg)
	}
	if !cfg.WireEmitStainlessTimeout || !cfg.WireGrowthEvent || !cfg.WirePromptCacheKeyPassthrough {
		t.Fatalf("optional wire switches not parsed: %+v", cfg)
	}
}

func TestNormalizeWireProfileUnknownFallsBackLegacy(t *testing.T) {
	cases := map[string]string{
		"":                config.WireProfileLegacy,
		"legacy":          config.WireProfileLegacy,
		"bogus":           config.WireProfileLegacy,
		"workbuddy":       config.WireProfileLegacy,
		"workbuddy-cli":   config.WireProfileWorkBuddyCLI,
		" WorkBuddy-CLI ": config.WireProfileWorkBuddyCLI,
	}
	for in, want := range cases {
		if got := config.NormalizeWireProfile(in); got != want {
			t.Fatalf("NormalizeWireProfile(%q)=%q want %q", in, got, want)
		}
	}
}

func TestNormalizeWirePlatformAndPrivateData(t *testing.T) {
	if got := config.NormalizeWirePlatform("windows-x64"); got != config.WirePlatformWindowsX64 {
		t.Fatalf("platform=%q", got)
	}
	if got := config.NormalizeWirePlatform("unknown"); got != config.WirePlatformMacOSARM64 {
		t.Fatalf("platform fallback=%q", got)
	}
	if got := config.NormalizeWirePrivateDataMode("false"); got != config.WirePrivateDataFalse {
		t.Fatalf("private mode=%q", got)
	}
	if got := config.NormalizeWirePrivateDataMode("official"); got != config.WirePrivateDataOfficial {
		t.Fatalf("private mode=%q", got)
	}
	if got := config.NormalizeWirePrivateDataMode("garbage"); got != config.WirePrivateDataTrue {
		t.Fatalf("private mode fallback=%q", got)
	}
}
