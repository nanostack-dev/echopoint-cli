package commands

import (
	"os"
	"strings"
	"testing"
)

func TestProfileAddKeepsTheStoredFrontendURLUnlessItIsPassed(t *testing.T) {
	isolateCLIEnvironment(t, "")
	add := func(args ...string) string {
		t.Helper()
		if _, stderr, code := runCLI(t, append([]string{"profile", "add", "qa"}, args...)...); code != 0 {
			t.Fatalf("exit %d, stderr %q", code, stderr)
		}
		stored, err := os.ReadFile(os.Getenv("ECHOPOINT_CONFIG"))
		if err != nil {
			t.Fatal(err)
		}
		return string(stored)
	}

	add("--api-url", "https://api.qa.example.com", "--frontend-url", "https://app.qa.example.com")
	if stored := add(
		"--api-url",
		"https://api2.qa.example.com",
	); !strings.Contains(
		stored,
		"https://app.qa.example.com",
	) ||
		!strings.Contains(stored, "https://api2.qa.example.com") {
		t.Errorf("a second add without --frontend-url stored\n%s", stored)
	}
	if stored := add(
		"--api-url",
		"https://api2.qa.example.com",
		"--frontend-url",
		"",
	); strings.Contains(
		stored,
		"app.qa",
	) {
		t.Errorf("an empty --frontend-url must clear the stored one\n%s", stored)
	}
}
