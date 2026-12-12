// Package safety decides whether a path may ever be removed.
//
// Every removal in diskundo goes through Guard.Check right before it happens,
// so the rules here are the last line of defence against bad rules, tampered
// plan files, or a filesystem that changed after the scan.
package safety

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Scope tells the guard what kind of removal is being attempted.
type Scope int

const (
	// ScopeDefault covers cache, log and uninstall targets.
	ScopeDefault Scope = iota
	// ScopeProjectArtifact covers build artifacts (node_modules, target, ...)
	// found by purge. These may live inside user folders such as ~/Documents,
	// but only when the directory name is a known artifact name.
	ScopeProjectArtifact
)

// UnsafeError explains why a path was refused.
type UnsafeError struct {
	Path   string
	Reason string
}

func (e *UnsafeError) Error() string { return fmt.Sprintf("refusing %s: %s", e.Path, e.Reason) }

// IsUnsafe reports whether err came from the guard.
func IsUnsafe(err error) bool {
	var u *UnsafeError
	return errors.As(err, &u)
}

// Locations under home that hold credentials, synced data or personal
// libraries. Nothing inside them (or above them) is ever removed.
var protectedHomeRel = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config",
	".password-store", ".local/share/keyrings",
	"Library/Keychains",
	"Library/Mobile Documents",
	"Library/CloudStorage",
	"Library/Mail",
	"Library/Messages",
	"Library/Photos",
	"Library/Safari",
	"Library/Accounts",
	"Library/Calendars",
	"Library/Cookies/Cookies.binarycookies",
	"Library/Application Support/AddressBook",
	"Library/Application Support/MobileSync",
	"Library/Application Support/com.apple.TCC",
	"Library/Application Support/com.apple.sharedfilelist",
	"Library/Group Containers/group.com.apple.notes",
	"Library/Containers/com.apple.Notes",
}

// Folders that hold the user's own files. Only purge artifacts may be
// removed from inside them.
var userDataRel = []string{"Documents", "Desktop", "Pictures", "Movies", "Music", "Public"}

// Bundle suffixes that are really user libraries (photos, music, projects).
var protectedSuffixes = []string{
	".photoslibrary", ".musiclibrary", ".tvlibrary", ".imovielibrary",
	".fcpbundle", ".logicx", ".keychain", ".keychain-db",
}

// Guard validates removal targets.
type Guard struct {
	home          string
	appDirs       []string
	protected     []string // lower-cased absolute paths
	userDirs      []string // lower-cased absolute paths
	artifactNames map[string]bool
}

// NewGuard builds a guard for home. appDirs are directories whose direct
// *.app children may be removed (uninstall). extraProtected are additional
// absolute paths the user never wants touched. artifactNames are the
// directory names purge may remove from user folders.
func NewGuard(home string, appDirs, extraProtected, artifactNames []string) (*Guard, error) {
	h, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, fmt.Errorf("resolve home: %w", err)
	}
	if !filepath.IsAbs(h) || h == "/" {
		return nil, fmt.Errorf("invalid home directory %q", h)
	}
	g := &Guard{home: h, artifactNames: map[string]bool{}}
	for _, d := range appDirs {
		if !filepath.IsAbs(d) {
			return nil, fmt.Errorf("app dir must be absolute: %q", d)
		}
		g.appDirs = append(g.appDirs, filepath.Clean(d))
	}
	for _, rel := range protectedHomeRel {
		g.protected = append(g.protected, lower(filepath.Join(h, rel)))
	}
	for _, p := range extraProtected {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("protected path must be absolute: %q", p)
		}
		g.protected = append(g.protected, lower(filepath.Clean(p)))
	}
	for _, rel := range userDataRel {
		g.userDirs = append(g.userDirs, lower(filepath.Join(h, rel)))
	}
	for _, n := range artifactNames {
		g.artifactNames[n] = true
	}
	return g, nil
}

// Home returns the resolved home directory.
func (g *Guard) Home() string { return g.home }

// APFS is case-insensitive by default, so every prefix comparison is done
// on lower-cased paths. Otherwise "~/library/keychains" would slip past a
// check for "~/Library/Keychains".
func lower(p string) string { return strings.ToLower(p) }

func within(p, root string) bool {
	return strings.HasPrefix(lower(p), lower(root)+string(filepath.Separator))
}

func sameOrRelated(p, root string) bool {
	return strings.EqualFold(p, root) || within(p, root) || within(root, p)
}

// Check returns nil only if p may be removed under scope.
func (g *Guard) Check(p string, scope Scope) error {
	deny := func(reason string) error { return &UnsafeError{Path: p, Reason: reason} }

	if p == "" || !filepath.IsAbs(p) {
		return deny("not an absolute path")
	}
	if filepath.Clean(p) != p {
		return deny("path is not normalized")
	}
	if strings.ContainsAny(p, "\x00\n\r") {
		return deny("path contains control characters")
	}
	for _, c := range strings.Split(p, string(filepath.Separator)) {
		lc := lower(c)
		if lc == ".git" {
			return deny("inside a .git directory")
		}
		for _, s := range protectedSuffixes {
			if strings.HasSuffix(lc, s) {
				return deny("inside a protected library (" + s + ")")
			}
		}
	}

	for _, ad := range g.appDirs {
		if strings.EqualFold(filepath.Dir(p), ad) {
			if !strings.HasSuffix(lower(p), ".app") {
				return deny("only .app bundles may be removed from " + ad)
			}
			return g.checkFS(p)
		}
	}

	if !within(p, g.home) {
		return deny("outside the home directory")
	}
	rel, err := filepath.Rel(g.home, p)
	if err != nil || !strings.Contains(rel, string(filepath.Separator)) {
		return deny("top-level home entries are never removed")
	}
	for _, pr := range g.protected {
		if sameOrRelated(p, pr) {
			return deny("protected location")
		}
	}
	isArtifact := g.artifactNames[filepath.Base(p)]
	if scope == ScopeProjectArtifact && !isArtifact {
		return deny("not a known build-artifact directory name")
	}
	for _, ud := range g.userDirs {
		if within(p, ud) && scope != ScopeProjectArtifact {
			return deny("inside a personal files folder")
		}
	}
	return g.checkFS(p)
}

// checkFS verifies the on-disk state: the target is not a symlink, no
// component of its parent path is a symlink, and it is not a mount point.
func (g *Guard) checkFS(p string) error {
	deny := func(reason string) error { return &UnsafeError{Path: p, Reason: reason} }
	fi, err := os.Lstat(p)
	if err != nil {
		return deny("cannot stat: " + err.Error())
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return deny("is a symbolic link")
	}
	parent := filepath.Dir(p)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return deny("parent path contains a symbolic link")
	}
	pfi, err := os.Lstat(parent)
	if err != nil {
		return deny("cannot stat parent: " + err.Error())
	}
	if dev(fi) != dev(pfi) {
		return deny("is a mount point")
	}
	return nil
}

func dev(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
