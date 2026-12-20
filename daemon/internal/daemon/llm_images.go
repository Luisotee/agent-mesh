package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// One-shot calls take at most this many images, each this big, and this much in all. Base64 grows the total by a
// third: 6 MiB of images is 8 MiB encoded, which with a 1 MiB prompt stays under Claude's 10 MB piped-stdin cap.
const (
	callImagesMax     = 8
	callImageBytesMax = 3_750_000 // 3.75 MiB
	callImagesTotal   = 6 << 20   // 6 MiB
)

// callImage is one image of a one-shot call: its sniffed MIME type and its bytes.
type callImage struct {
	mime string
	data []byte
}

// checkCallImages sniffs each image's type (PNG, JPEG, GIF or WebP) and enforces the count and size limits.
func checkCallImages(raw [][]byte) ([]callImage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > callImagesMax {
		return nil, fmt.Errorf("%d images: at most %d per call", len(raw), callImagesMax)
	}
	var out []callImage
	total := 0
	for i, b := range raw {
		if len(b) > callImageBytesMax {
			return nil, fmt.Errorf("image %d is %d bytes: at most %d (3.75 MiB)", i+1, len(b), callImageBytesMax)
		}
		total += len(b)
		mime := http.DetectContentType(b)
		switch mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, fmt.Errorf("image %d is not a PNG, JPEG, GIF or WebP (it sniffs as %q)", i+1, mime)
		}
		out = append(out, callImage{mime: mime, data: b})
	}
	if total > callImagesTotal {
		return nil, fmt.Errorf("the images come to %d bytes: at most %d (6 MiB) per call", total, callImagesTotal)
	}
	return out, nil
}

// catalogImages is whether a catalog route takes image input: the route's own `images` when set, else the model's.
// Unknown counts as no, so a model is never sent images it might ignore.
func catalogImages(m settings.CatalogModel, rt settings.CatalogRoute) bool {
	if rt.Images != nil {
		return *rt.Images
	}
	return m.Images != nil && *m.Images
}

// backendImages says whether a CLI's one-shot call can pass images at all, and why not when it can't. agy's headless
// `-p` takes text only; `opencode run` has no image path for a call with every tool denied.
func backendImages(kind string) string {
	switch kind {
	case "agy":
		return "agy's headless mode takes text only"
	case opencode.Kind:
		return "`opencode run` has no image path for a one-shot call"
	}
	return ""
}

// imageSkip says why a pick can't take a call's images ("" when it can): a local engine by its own live flag, a
// CLI whose one-shot mode has no image path by its reason (an OpenCode Go model goes through Claude Code's gateway
// when that is usable), and a catalog route by `images` (unknown is no).
func (d *Daemon) imageSkip(ctx context.Context, kind, model string, catalogImages bool) string {
	if isLocalModel(model) {
		spec, _, ok := d.localSpec(model)
		if !ok {
			return "the local engine is down"
		}
		if !spec.Images {
			return "the local engine's model takes no image input"
		}
		return ""
	}
	if kind == opencode.Kind && goModel(kind, model) && d.goGatewayReason(ctx) == "" {
		// An OpenCode Go model goes through Claude Code's gateway: its own image flag decides, as any catalog route's does.
		if catalogImages {
			return ""
		}
		return "image input not known (catalog `images`)"
	}
	if why := backendImages(kind); why != "" {
		return why
	}
	if !catalogImages {
		return "image input not known (catalog `images`)"
	}
	return ""
}

// claudeStreamInput is the one stdin line of a `claude -p --input-format stream-json` call: a user turn of the
// prompt and each image, base64 encoded.
func claudeStreamInput(q oneShotReq) ([]byte, error) {
	content := []map[string]any{{"type": "text", "text": q.Prompt}}
	for _, im := range q.Images {
		content = append(content, map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": im.mime, "data": base64.StdEncoding.EncodeToString(im.data)}})
	}
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// parseClaudeStreamResult reads the final `result` line of a stream-json answer, found by its decoded type.
func parseClaudeStreamResult(out string) (claudeHeadlessResult, error) {
	var last string
	for _, line := range strings.Split(out, "\n") {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &head) == nil && head.Type == "result" {
			last = line
		}
	}
	if last == "" {
		return claudeHeadlessResult{}, fmt.Errorf("no result in the output: %s", lastChars(strings.TrimSpace(out), 1000))
	}
	return parseClaudeHeadless(last)
}

// openAIImageContent is a user message's content for an OpenAI-compatible engine: the prompt, then each image as a
// data URL.
func openAIImageContent(q oneShotReq) []map[string]any {
	content := []map[string]any{{"type": "text", "text": q.Prompt}}
	for _, im := range q.Images {
		url := "data:" + im.mime + ";base64," + base64.StdEncoding.EncodeToString(im.data)
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
	}
	return content
}

// catalogImagesFor is whether the catalog route a named model is on takes image input (unknown is no).
func (d *Daemon) catalogImagesFor(r store.Reader, kind, model string) bool {
	for _, m := range d.catalog(r) {
		if rt, ok := m.Routes[kind]; ok && rt.ID == model {
			return catalogImages(m, rt)
		}
	}
	return false
}

// writeCallImages writes each image into dir (0600, named by its index and extension) and returns the paths, for a
// CLI that takes images as files.
func writeCallImages(dir string, images []callImage) ([]string, error) {
	var paths []string
	for i, im := range images {
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[im.mime]
		p := filepath.Join(dir, fmt.Sprintf("image-%d%s", i+1, ext))
		if err := os.WriteFile(p, im.data, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// openCodeImage is the image input OpenCode's live listing states for a model: known only when the listing says so.
func (d *Daemon) openCodeImage(model string) (takes, known bool) {
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	takes, known = d.rt.openCode.images[model]
	return takes, known
}

// routeImages is whether a pick takes image input: OpenCode's live listing when it states the capability, else the
// catalog's flag for the route.
func (d *Daemon) routeImages(kind, model string, catalogTakes bool) bool {
	if kind == opencode.Kind {
		if live, known := d.openCodeImage(model); known {
			return live
		}
	}
	return catalogTakes
}
