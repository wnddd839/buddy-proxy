package models

import (
	"strings"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/config"
	"github.com/wnddd839/codebuddy-proxy/internal/provider"
)

func getModelHeader(h map[string][]string, name string) string {
	if v := h[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func TestFix2ModelsIdentityAppliedUnderWorkBuddyCLIWire(t *testing.T) {
	client := provider.NewClient(config.Config{WireProfile: config.WireProfileWorkBuddyCLI})

	cliOut := withCLIIdentity(provider.ChatOptions{
		Site: "domestic", Product: "workbuddy", UserID: "u-1",
		ExtraHeaders: map[string]string{
			"X-IDE-Type": "Attacker", "X-IDE-Name": "Attacker", "User-Agent": "attacker/1.0",
			"X-Product-Version": "9.9.9", "Authorization": "Bearer attacker",
		},
	})
	cliHeaders, _ := client.BuildProtocolDirectHeaders(cliOut)
	if getModelHeader(cliHeaders, "X-IDE-Type") != "CLI" ||
		getModelHeader(cliHeaders, "X-IDE-Name") != "CLI" ||
		getModelHeader(cliHeaders, "X-IDE-Version") != config.DefaultIDEVersion {
		t.Fatalf("CLI identity not applied: %v", cliHeaders)
	}
	wantCLIUA := "CLI/" + config.DefaultIDEVersion + " CodeBuddy/" + config.DefaultIDEVersion
	if got := getModelHeader(cliHeaders, "User-Agent"); got != wantCLIUA {
		t.Fatalf("CLI UA=%q want %q", got, wantCLIUA)
	}
	if getModelHeader(cliHeaders, "X-Product-Version") != "" || getModelHeader(cliHeaders, "X-Env-ID") != "" {
		t.Fatalf("CLI identity should drop product/env headers: %v", cliHeaders)
	}
	if getModelHeader(cliHeaders, "Authorization") == "Bearer attacker" {
		t.Fatalf("attacker Authorization leaked: %v", cliHeaders)
	}

	desktopOut := withDesktopIdentity(provider.ChatOptions{
		Site: "domestic", Product: "workbuddy", UserID: "u-1",
		ExtraHeaders: map[string]string{
			"X-IDE-Type": "Attacker", "User-Agent": "attacker/1.0", "X-Product-Version": "9.9.9",
		},
	})
	desktopHeaders, _ := client.BuildProtocolDirectHeaders(desktopOut)
	if getModelHeader(desktopHeaders, "X-IDE-Type") != "WorkBuddy" ||
		getModelHeader(desktopHeaders, "X-IDE-Name") != "WorkBuddy" ||
		getModelHeader(desktopHeaders, "X-IDE-Version") != workbuddyDesktopVersion ||
		getModelHeader(desktopHeaders, "X-Product-Version") != workbuddyDesktopVersion ||
		getModelHeader(desktopHeaders, "X-Env-ID") != "production" {
		t.Fatalf("Desktop identity not applied: %v", desktopHeaders)
	}
	ua := getModelHeader(desktopHeaders, "User-Agent")
	if !strings.HasPrefix(ua, "WorkBuddy/"+workbuddyDesktopVersion+" ") || strings.Contains(ua, "attacker") {
		t.Fatalf("Desktop UA not applied: %q", ua)
	}
}
