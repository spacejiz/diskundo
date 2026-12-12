// Package uninstall finds an app bundle and the files it left in ~/Library.
//
// Leftovers are matched by exact bundle identifier or exact app name only,
// never by substring, so uninstalling "Notion" cannot touch "Notion Calendar".
package uninstall

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)+$`)

// App is an installed application.
type App struct {
	Name     string // "Visual Studio Code"
	Path     string // /Applications/Visual Studio Code.app
	BundleID string // com.microsoft.VSCode
}

// List returns the apps directly inside dirs.
func List(dirs []string) []App {
	var out []App
	for _, d := range dirs {
		des, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, de := range des {
			if !de.IsDir() || !strings.HasSuffix(de.Name(), ".app") {
				continue
			}
			p := filepath.Join(d, de.Name())
			out = append(out, App{Name: strings.TrimSuffix(de.Name(), ".app"), Path: p, BundleID: BundleID(p)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// Find returns apps whose name equals query (case-insensitive, ".app"
// optional). If none match exactly, suggestions holds apps containing query.
func Find(dirs []string, query string) (exact, suggestions []App) {
	q := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(query), ".app"))
	for _, a := range List(dirs) {
		n := strings.ToLower(a.Name)
		if n == q || strings.EqualFold(a.BundleID, q) {
			exact = append(exact, a)
		} else if q != "" && strings.Contains(n, q) {
			suggestions = append(suggestions, a)
		}
	}
	return exact, suggestions
}

// BundleID reads CFBundleIdentifier from the app's Info.plist.
func BundleID(appPath string) string {
	out, err := exec.Command("plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-",
		filepath.Join(appPath, "Contents", "Info.plist")).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// CheckRemovable refuses Apple apps and apps without a usable bundle id.
func CheckRemovable(a App) error {
	if a.BundleID == "" {
		return errors.New("cannot read the app's bundle identifier")
	}
	if !bundleIDPattern.MatchString(a.BundleID) {
		return fmt.Errorf("suspicious bundle identifier %q", a.BundleID)
	}
	if a.Name == "" || strings.HasPrefix(a.Name, ".") || strings.ContainsAny(a.Name, "/\x00\n\r") {
		return fmt.Errorf("suspicious app name %q", a.Name)
	}
	if strings.HasPrefix(strings.ToLower(a.BundleID), "com.apple.") {
		return errors.New("Apple apps are part of macOS and are not uninstalled")
	}
	return nil
}

// IsRunning reports whether a process from the bundle is running.
func IsRunning(a App) bool {
	// pgrep takes a regular expression; app paths often contain "+" or "(".
	err := exec.Command("pgrep", "-f", "--", regexp.QuoteMeta(a.Path+"/Contents/")).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false // no match
	}
	// Running (exit 0) or pgrep failed: assume running, never the other way round.
	return true
}

// Leftover is a file associated with an app.
type Leftover struct {
	Path   string
	Reason string // "bundle id" or "app name"
	Data   bool   // holds user data (settings, documents) rather than caches
}

// Leftovers returns existing files in ~/Library that belong to a.
func Leftovers(home string, a App) []Leftover {
	lib := filepath.Join(home, "Library")
	id, name := escapeGlob(a.BundleID), escapeGlob(a.Name)
	type cand struct {
		pattern string
		reason  string
		data    bool
	}
	cands := []cand{
		{"Application Support/" + id, "bundle id", true},
		{"Application Support/" + name, "app name", true},
		{"Application Scripts/" + id, "bundle id", false},
		{"Caches/" + id, "bundle id", false},
		{"Caches/" + name, "app name", false},
		{"Containers/" + id, "bundle id", true},
		{"Group Containers/*." + id, "bundle id", true},
		{"Preferences/" + id + ".plist", "bundle id", true},
		{"Preferences/ByHost/" + id + ".*.plist", "bundle id", true},
		{"Saved Application State/" + id + ".savedState", "bundle id", false},
		{"HTTPStorages/" + id, "bundle id", false},
		{"HTTPStorages/" + id + ".binarycookies", "bundle id", false},
		{"WebKit/" + id, "bundle id", false},
		{"Cookies/" + id + ".binarycookies", "bundle id", false},
		{"Logs/" + id, "bundle id", false},
		{"Logs/" + name, "app name", false},
		{"LaunchAgents/" + id + ".plist", "bundle id", false},
		{"LaunchAgents/" + id + ".*.plist", "bundle id", false},
	}
	seen := map[string]bool{}
	var out []Leftover
	for _, c := range cands {
		catDir := filepath.Join(lib, filepath.Dir(c.pattern))
		matches, _ := filepath.Glob(catDir + "/" + filepath.Base(c.pattern))
		for _, m := range matches {
			// Each match must be a real entry directly inside its category
			// folder, never the folder itself or something above it.
			if filepath.Dir(m) != catDir || filepath.Clean(m) != m || strings.HasPrefix(filepath.Base(m), ".") {
				continue
			}
			if seen[strings.ToLower(m)] {
				continue
			}
			seen[strings.ToLower(m)] = true
			out = append(out, Leftover{Path: m, Reason: c.reason, Data: c.data})
		}
	}
	return out
}

// escapeGlob escapes glob metacharacters in names so only the deliberate
// "*" wildcards in the patterns above can match more than one file.
func escapeGlob(p string) string {
	r := strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`)
	return r.Replace(p)
}

// UnloadLaunchAgent stops a per-user LaunchAgent before its plist is moved.
func UnloadLaunchAgent(plistPath string) {
	if !strings.Contains(plistPath, "/Library/LaunchAgents/") {
		return
	}
	_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%d", os.Getuid()), plistPath).Run()
}
