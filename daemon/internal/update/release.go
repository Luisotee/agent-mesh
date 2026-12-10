// Package update is the daemon's self-update: it looks for a newer signed release on GitHub, verifies it against the
// pinned minisign key, and (through a helper process) installs it with the release's own installer and rolls back if
// the new daemon does not come up. A dev or unmanaged build never checks or installs.
package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is the GitHub repository releases come from.
const Repo = "Luisotee/agent-mesh"

// APIBase is where GitHub's API answers; a test or a mirror points it elsewhere.
var APIBase = "https://api.github.com"

//go:embed minisign.pub
var keyFile embed.FS

// Asset is one file of a release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// Release is a GitHub release, the fields this package reads.
type Release struct {
	Tag         string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []Asset   `json:"assets"`
}

// PinnedKey is the release public key copied from release/minisign.pub.
func PinnedKey() (PublicKey, error) {
	b, err := keyFile.ReadFile("minisign.pub")
	if err != nil {
		return PublicKey{}, err
	}
	return ParsePublicKey(string(b))
}

// HTTPClient is the client the checker and the downloader use: a short timeout, no redirect surprises.
func HTTPClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second}
}

func apiGet(ctx context.Context, c *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "agent-mesh-updater")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		switch resp.StatusCode {
		case http.StatusForbidden, http.StatusTooManyRequests:
			return fmt.Errorf("GitHub refused the check (rate limit, %s): %s", resp.Status, strings.TrimSpace(string(body)))
		default:
			return fmt.Errorf("GitHub answered %s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Check looks for the newest release and says whether it is newer than current. It returns the release only when it
// is. No error is a real failure to look; "" as latest means there is no release yet.
func Check(ctx context.Context, c *http.Client, current string, includePrereleases bool) (*Release, error) {
	list, err := releases(ctx, c, includePrereleases)
	if err != nil {
		return nil, err
	}
	var newest *Release
	for i := range list {
		r := &list[i]
		if newest == nil || CompareVersions(r.Tag, newest.Tag) > 0 {
			newest = r
		}
	}
	if newest == nil {
		return nil, nil
	}
	if CompareVersions(newest.Tag, current) <= 0 {
		return nil, nil
	}
	return newest, nil
}

// FindRelease looks a release up by tag, under the same prerelease rule a check used, so the tag a status file holds
// is still installable after a newer prerelease appears.
func FindRelease(ctx context.Context, c *http.Client, tag string, includePrereleases bool) (*Release, error) {
	list, err := releases(ctx, c, includePrereleases)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Tag == tag {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("release %s is no longer on GitHub", tag)
}

// releases lists GitHub's releases, dropping drafts and (unless asked) prereleases.
func releases(ctx context.Context, c *http.Client, includePrereleases bool) ([]Release, error) {
	var all []Release
	if err := apiGet(ctx, c, APIBase+"/repos/"+Repo+"/releases?per_page=100", &all); err != nil {
		return nil, err
	}
	out := all[:0]
	for _, r := range all {
		if r.Draft || (!includePrereleases && r.Prerelease) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// (r *Release) ArchiveName is the archive this host installs from a release: the tag keeps its "v".
func (r *Release) ArchiveName(goos, goarch string) string {
	if goos == "windows" {
		return "agent-mesh_" + r.Tag + "_windows_" + goarch + ".zip"
	}
	return "agent-mesh_" + r.Tag + "_" + goos + "_" + goarch + ".tar.gz"
}

func (r *Release) asset(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return Asset{}, false
}

// AssetNamed returns one asset of the release by name, or an error naming what is missing.
func (r *Release) AssetNamed(name string) (Asset, error) {
	a, ok := r.asset(name)
	if !ok {
		return Asset{}, fmt.Errorf("release %s has no %s", r.Tag, name)
	}
	return a, nil
}

// AssetFor returns the archive asset for the host, or an error naming what the release does not ship.
func (r *Release) AssetFor(goos, goarch string) (Asset, error) {
	name := r.ArchiveName(goos, goarch)
	a, ok := r.asset(name)
	if !ok {
		return Asset{}, fmt.Errorf("release %s has no %s", r.Tag, name)
	}
	return a, nil
}

// CompareVersions orders two tags the way a release does: v1.2.3, with a prerelease below its release and build
// metadata ignored. A dev version ("0.1.0-dev") is below any release.
func CompareVersions(a, b string) int {
	ac, apre := splitVersion(a)
	bc, bpre := splitVersion(b)
	for i := 0; i < 3; i++ {
		if ac[i] != bc[i] {
			if ac[i] < bc[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case apre == "" && bpre == "":
		return 0
	case apre == "":
		return 1
	case bpre == "":
		return -1
	}
	return comparePrerelease(apre, bpre)
}

// comparePrerelease orders two prerelease strings by dot-separated identifiers: numeric ones by value, so rc.10 is
// newer than rc.2, and a numeric identifier is below an alphanumeric one.
func comparePrerelease(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, y := as[i], bs[i]
		xn, xerr := strconv.Atoi(x)
		yn, yerr := strconv.Atoi(y)
		switch {
		case xerr == nil && yerr == nil && xn != yn:
			if xn < yn {
				return -1
			}
			return 1
		case xerr == nil && yerr != nil:
			return -1
		case xerr != nil && yerr == nil:
			return 1
		case x != y:
			return strings.Compare(x, y)
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	}
	return 0
}

func splitVersion(v string) ([3]int, string) {
	var core [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	pre := ""
	if i := strings.IndexByte(v, '-'); i >= 0 {
		pre = v[i+1:]
		v = v[:i]
	}
	for i, part := range strings.SplitN(v, ".", 3) {
		if i > 2 {
			break
		}
		core[i], _ = strconv.Atoi(part)
	}
	return core, pre
}

// Download verifies a release's checksums against the pinned key, verifies the archive, and extracts it under dest.
// It returns the extracted tree's root.
func Download(ctx context.Context, c *http.Client, r *Release, dest string) (string, error) {
	pk, err := PinnedKey()
	if err != nil {
		return "", err
	}
	archive, err := r.AssetFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	sums, ok := r.asset("SHA256SUMS")
	if !ok {
		return "", fmt.Errorf("release %s has no SHA256SUMS", r.Tag)
	}
	sumsSig, ok := r.asset("SHA256SUMS.minisig")
	if !ok {
		return "", fmt.Errorf("release %s is not signed (no SHA256SUMS.minisig)", r.Tag)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", err
	}
	sumsPath := filepath.Join(dest, "SHA256SUMS")
	sigPath := filepath.Join(dest, "SHA256SUMS.minisig")
	archivePath := filepath.Join(dest, archive.Name)
	for _, f := range []struct{ url, path string }{{sums.URL, sumsPath}, {sumsSig.URL, sigPath}, {archive.URL, archivePath}} {
		if err := download(ctx, c, f.url, f.path); err != nil {
			return "", err
		}
	}
	sumsData, err := os.ReadFile(sumsPath)
	if err != nil {
		return "", err
	}
	sigData, err := os.ReadFile(sigPath)
	if err != nil {
		return "", err
	}
	if err := VerifyMinisign(pk, sumsData, string(sigData)); err != nil {
		return "", fmt.Errorf("release %s: %w", r.Tag, err)
	}
	want, err := sumFor(string(sumsData), archive.Name)
	if err != nil {
		return "", err
	}
	if err := checkSum(archivePath, want); err != nil {
		return "", err
	}
	return extract(archivePath, dest)
}

func download(ctx context.Context, c *http.Client, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "agent-mesh-updater")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func sumFor(sums, name string) (string, error) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no %s", name)
}

func checkSum(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("%s: checksum %s, wanted %s", filepath.Base(path), got, want)
	}
	return nil
}

func extract(archivePath, dest string) (string, error) {
	if strings.HasSuffix(archivePath, ".zip") {
		return extractZip(archivePath, dest)
	}
	return extractTarGz(archivePath, dest)
}

func safeJoin(dest, name string) (string, error) {
	clean := filepath.Clean(name)
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return "", fmt.Errorf("archive entry %q is outside the tree", name)
	}
	return filepath.Join(dest, clean), nil
}

func extractTarGz(archivePath, dest string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	root := ""
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		rel := filepath.Clean(h.Name)
		if root == "" {
			root = strings.Split(rel, string(filepath.Separator))[0]
		}
		p, err := safeJoin(dest, h.Name)
		if err != nil {
			return "", err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return "", err
			}
			out, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(h.Mode)&0o777)
			if err != nil {
				return "", err
			}
			if _, err := io.Copy(out, tr); err != nil { //nolint:gosec // G110: the archive is extracted only after its SHA256SUMS and signature are verified.
				out.Close()
				return "", err
			}
			out.Close()
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return "", err
			}
			_ = os.Remove(p)
			if err := os.Symlink(h.Linkname, p); err != nil {
				return "", err
			}
		}
	}
	if root == "" {
		return "", errors.New("the archive is empty")
	}
	return filepath.Join(dest, root), nil
}

func extractZip(archivePath, dest string) (string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	root := ""
	for _, f := range zr.File {
		rel := filepath.Clean(f.Name)
		if root == "" {
			root = strings.Split(rel, string(filepath.Separator))[0]
		}
		p, err := safeJoin(dest, f.Name)
		if err != nil {
			return "", err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return "", err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		out, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, f.Mode()&0o777)
		if err != nil {
			rc.Close()
			return "", err
		}
		if _, err := io.Copy(out, rc); err != nil { //nolint:gosec // G110: the archive is extracted only after its SHA256SUMS and signature are verified.
			rc.Close()
			out.Close()
			return "", err
		}
		rc.Close()
		out.Close()
	}
	if root == "" {
		return "", errors.New("the archive is empty")
	}
	return filepath.Join(dest, root), nil
}
