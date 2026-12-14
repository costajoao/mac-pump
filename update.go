package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	latestURL = "https://api.github.com/repos/costajoao/mac-pump/releases/latest"
	formula   = "costajoao/tap/mac-pump"
)

var releaseTag = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

// fetchLatest asks GitHub for the newest release and returns its version, "1.2.3".
// The answer is only accepted when it looks exactly like a version.
func fetchLatest(url string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mac-pump")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release check answered %s", resp.Status)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", err
	}
	if !releaseTag.MatchString(release.Tag) {
		return "", fmt.Errorf("release check returned an unexpected version")
	}
	return strings.TrimPrefix(release.Tag, "v"), nil
}

// newer reports whether version a is higher than b. Anything that is not a
// version is never newer.
func newer(a, b string) bool {
	x, y := releaseTag.FindStringSubmatch(a), releaseTag.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}

// checkLatest remembers the newest release in the state folder, where `scan`
// and the app read it without touching the network.
func checkLatest(state, url string) (string, error) {
	latest, err := fetchLatest(url)
	if err != nil {
		return "", err
	}
	_ = os.MkdirAll(state, 0o755)
	return latest, os.WriteFile(filepath.Join(state, "latest"), []byte(latest+"\n"), 0o644)
}

// updateAvailable returns the newer version the last check found, or "".
func updateAvailable(state string) string {
	data, _ := os.ReadFile(filepath.Join(state, "latest"))
	if latest := strings.TrimSpace(string(data)); newer(latest, version) {
		return latest
	}
	return ""
}

// upgrade installs the newest release through Homebrew, the only installer that
// can replace this binary safely. Other installs are told where to look.
func upgrade(home string) error {
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil || !strings.Contains(self, "/Cellar/") || !have("brew") {
		return fmt.Errorf("this copy was not installed with Homebrew; get the new version at https://github.com/costajoao/mac-pump/releases")
	}
	// Homebrew refreshes its formulas only now and then, so right after a release
	// `brew upgrade` alone may not know the new version yet.
	for _, args := range [][]string{{"update"}, {"upgrade", formula}} {
		cmd := exec.Command("brew", args...)
		cmd.Dir = home
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	return nil
}

func cmdUpdate(home string, checkOnly bool) error {
	latest, err := checkLatest(filepath.Dir(configPath(home)), latestURL)
	if err != nil {
		return err
	}
	if !newer(latest, version) {
		fmt.Printf("MacPump %s is the newest version.\n", version)
		return nil
	}
	fmt.Printf("MacPump %s is available (this is %s).\n", latest, version)
	if checkOnly {
		return nil
	}
	return upgrade(home)
}
