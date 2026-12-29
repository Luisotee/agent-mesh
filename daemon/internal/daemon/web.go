package daemon

import (
	"context"
	"errors"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
)

// The browser client (`web/dist-web`), served from a directory beside the
// daemon's binaries (`<lib>/web`, `meshd --web-dir`) on the loopback address `meshd --web` listens on. Nothing is
// embedded: the build needs Node, which `go build` must not (README, "Web client").

// webCSP is the page's Content-Security-Policy, sent as a header. A script comes only from the page's own files (no
// inline script, no eval): the page keeps its token in storage, so a script injected into it would read the token.
// Styles allow inline because the UI sets style attributes; a connection only goes back to the origin the page came
// from, which is the user's own daemon.
const webCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self'; media-src 'self' blob:; worker-src 'self'; manifest-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// webTypes are the content types of the files a web build holds, so a platform whose registry maps `.js` to
// `text/plain` (Windows can) still serves a script a browser will run.
var webTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".woff2":       "font/woff2",
	".woff":        "font/woff",
	".map":         "application/json",
}

// webHandler serves the web client's files from root: a file by its path, and the page itself (index.html) for any
// other path with no extension, so a link into the app opens it. Only GET and HEAD; the API's paths never reach it.
func webHandler(root fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := path.Clean("/" + r.URL.Path)
		if p == "/v1" || strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/agentmesh.") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(p, "/")
		if name == "" {
			name = "index.html"
		}
		f, st, err := openWebFile(root, name)
		if errors.Is(err, fs.ErrNotExist) && path.Ext(name) == "" {
			name = "index.html"
			f, st, err = openWebFile(root, name)
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		rs, ok := f.(readSeeker)
		if !ok {
			http.Error(w, "not servable", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		ct := webTypes[path.Ext(name)]
		if ct == "" {
			ct = mime.TypeByExtension(path.Ext(name))
		}
		if ct != "" {
			h.Set("Content-Type", ct)
		}
		h.Set("Content-Security-Policy", webCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if strings.HasPrefix(name, "assets/") {
			// Content-hashed by the build: a new build has new names.
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			// The page, the service worker and the manifest are always asked for again, so the page is never older
			// than the daemon that serves it.
			h.Set("Cache-Control", "no-cache")
		}
		http.ServeContent(w, r, name, st.ModTime(), rs)
	})
}

type readSeeker interface {
	Read([]byte) (int, error)
	Seek(int64, int) (int64, error)
}

func openWebFile(root fs.FS, name string) (fs.File, fs.FileInfo, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if st.IsDir() {
		f.Close()
		return nil, nil, fs.ErrNotExist
	}
	return f, st, nil
}

// webRoot is the directory the web client is served from, or nil when there is none (the daemon then serves no page and
// the API only). A directory without an index.html is none.
func webRoot(dir string) fs.FS {
	if dir == "" {
		return nil
	}
	if st, err := os.Stat(dir + string(os.PathSeparator) + "index.html"); err != nil || st.IsDir() {
		return nil
	}
	return os.DirFS(dir)
}

// loopbackHost reports whether host (`127.0.0.1:47600`, `localhost:47600`, `[::1]:47600`) is a loopback name with
// the given port.
func loopbackHost(host string, port int) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// allowBrowserHost is auth.BrowserPolicy's AllowHost: a Host header that names the web listener's own loopback
// address. Another name, such as a rebound DNS name that points at this machine, is not one.
func (d *Daemon) allowBrowserHost(host string) bool {
	port := int(d.webPort.Load())
	return port != 0 && loopbackHost(host, port)
}

// webURL is the address that opens the web client (the one the listener is bound to, so a `--web [::1]:47600` gives a
// link that reaches it), or "" when this daemon serves none.
func (d *Daemon) webURL() string {
	if d.webPort.Load() == 0 || d.web == nil || d.info.Web == "" {
		return ""
	}
	return "http://" + d.info.Web + "/"
}

// webPortsTried is how many ports after the default one a busy web client looks at.
const webPortsTried = 20

// listenWeb listens for the web client: at the address it had last time, else the configured one, else (Config.WebMoves)
// the next free port. The one it got is kept in the state dir, since a browser's sign-in belongs to the page's address.
func (d *Daemon) listenWeb() (net.Listener, error) {
	want, kept := d.cfg.Web, filepath.Join(d.paths.Dir, "web-address")
	if !d.cfg.WebMoves {
		return listenLoopback(want)
	}
	if raw, err := os.ReadFile(kept); err == nil && strings.TrimSpace(string(raw)) != "" {
		want = strings.TrimSpace(string(raw))
	}
	l, err := listenLoopback(want)
	if err == nil {
		return l, nil
	}
	host, port, serr := net.SplitHostPort(d.cfg.Web)
	first, perr := strconv.Atoi(port)
	if serr != nil || perr != nil || first == 0 {
		return nil, err
	}
	for p := first; p <= first+webPortsTried; p++ {
		addr := net.JoinHostPort(host, strconv.Itoa(p))
		if addr == want {
			continue
		}
		l, lerr := listenLoopback(addr)
		if lerr != nil {
			continue
		}
		if werr := fsutil.WriteAtomic(kept, []byte(addr+"\n"), 0o600); werr != nil {
			d.log.Warn("keeping the web client's address", "err", werr)
		}
		d.log.Warn("the web client moved: its address was busy", "from", want, "to", addr, "err", err)
		d.webMovedFrom = want
		return l, nil
	}
	return nil, err
}

// webSkippedNotice tells the user, outside any run, that the web client's address could not be taken: it moved to
// another one, or is not served. A busy port is loud because another local process may be holding it: it would serve the
// page's own origin and could read the token the page keeps (`daemon/README.md`, "Web client"). A dev meshd beside the
// live one, or the one in WSL beside Windows' own, is the harmless cause; the notice says both.
func (d *Daemon) webSkippedNotice(ctx context.Context) {
	n := &notice.Notice{Kind: notice.Error, Title: say.Say("The web client is not served"),
		Body: say.Say("meshd could not listen on {address}. Another meshd may hold it; if nothing of yours does, another program on this machine does: do not sign in a browser at that address.", d.cfg.Web),
		Tab:  notice.TabOverview, ForUser: true, Tag: "web-listener"}
	if d.webMovedFrom != "" {
		n.Title = say.Say("The web client has a new address")
		n.Body = say.Say("It is at {address} now, because another program holds {old}: another meshd, or something that is not yours. Sign browsers in at the new address, never at the old one.", d.info.Web, d.webMovedFrom)
	}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{}, n)
	} else {
		_, _ = d.record(ctx, "", n)
	}
}
