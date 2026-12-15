package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// renderImage renders an image file as ANSI truecolor half-blocks that fit in
// maxCols columns and maxRows terminal rows. A character cell holds two pixels.
func renderImage(path string, maxCols, maxRows int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return "", err
	}
	var target [2]int
	{
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w <= 0 || h <= 0 {
			return "", fmt.Errorf("empty image")
		}
		if maxCols < 8 {
			maxCols = 8
		}
		if maxRows < 2 {
			maxRows = 2
		}
		scale := min(float64(maxCols)/float64(w), float64(maxRows*2)/float64(h))
		if scale > 1 {
			scale = 1
		}
		target = [2]int{max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))}
	}
	tw, th := target[0], target[1]
	rows := (th + 1) / 2

	b := img.Bounds()
	var sb strings.Builder
	for ty := 0; ty < rows; ty++ {
		for tx := 0; tx < tw; tx++ {
			top := sampleCell(img, b, tx, ty*2, tw, th)
			bot := sampleCell(img, b, tx, ty*2+1, tw, th)
			fmt.Fprintf(&sb, "\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀",
				top[0], top[1], top[2], bot[0], bot[1], bot[2])
		}
		sb.WriteString("\x1b[0m")
		if ty < rows-1 {
			sb.WriteString("\n")
		}
	}
	return sb.String(), nil
}

func sampleCell(img image.Image, b image.Rectangle, tx, py, tw, th int) [3]uint8 {
	w, h := b.Dx(), b.Dy()
	x0 := b.Min.X + tx*w/tw
	x1 := b.Min.X + (tx+1)*w/tw
	y0 := b.Min.Y + py*h/th
	y1 := b.Min.Y + (py+1)*h/th
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if y1 <= y0 {
		y1 = y0 + 1
	}
	// Sample at most an 8x8 grid per cell so large photos stay fast.
	stepX := max(1, (x1-x0)/8)
	stepY := max(1, (y1-y0)/8)
	var sr, sg, sb, n uint32
	for y := y0; y < y1; y += stepY {
		for x := x0; x < x1; x += stepX {
			// RGBA returns premultiplied components, which is exactly the blend
			// onto a black background for transparent images.
			r, g, bl, _ := img.At(x, y).RGBA()
			sr += r >> 8
			sg += g >> 8
			sb += bl >> 8
			n++
		}
	}
	if n == 0 {
		return [3]uint8{0, 0, 0}
	}
	return [3]uint8{uint8(sr / n), uint8(sg / n), uint8(sb / n)}
}

func imagePathFromArg(arg, workdir string) string {
	arg = strings.TrimSpace(arg)
	arg = strings.Trim(arg, `"'`)
	if arg == "" {
		return ""
	}
	arg = strings.TrimPrefix(arg, "file://")
	if u, err := url.PathUnescape(arg); err == nil {
		arg = u
	}
	if strings.HasPrefix(arg, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			arg = filepath.Join(home, arg[2:])
		}
	}
	if !filepath.IsAbs(arg) && workdir != "" {
		arg = filepath.Join(workdir, arg)
	}
	return arg
}

func isImageFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

var mdImageRE = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

// localImages extracts existing local image paths referenced in markdown or
// mentioned directly in text.
func localImages(md, workdir string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		p := imagePathFromArg(raw, workdir)
		if p == "" || seen[p] || !isImageFile(p) {
			return
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, m := range mdImageRE.FindAllStringSubmatch(md, -1) {
		add(m[1])
	}
	for _, tok := range strings.Fields(md) {
		tok = strings.Trim(tok, "\"'`()[]{}<>,;:.")
		if isImageFile(tok) {
			add(tok)
		}
	}
	return out
}

func chatImageColsRows(w io.Writer) (int, int) {
	cols := termWidth(w) - 2
	rows := max(4, termHeight(w)-4)
	if rows > 20 {
		rows = 20
	}
	return cols, rows
}

// renderChatImages returns an ANSI block for each unseen image path, prefixed
// with a dim label. The paths are marked as shown in shown when non-nil.
func renderChatImages(paths []string, shown map[string]bool, cols, rows int) string {
	var b strings.Builder
	for _, p := range paths {
		if shown != nil {
			if shown[p] {
				continue
			}
			shown[p] = true
		}
		img, err := renderImage(p, cols, rows)
		if err != nil {
			continue
		}
		b.WriteString("\n" + cDim + "🖼 " + filepath.Base(p) + cReset + "\n")
		b.WriteString(img)
	}
	return b.String()
}

// showTextImages renders image paths mentioned in a chat message.
func showTextImages(w io.Writer, text, workdir string, shown map[string]bool) {
	if !isTTY(w) {
		return
	}
	paths := localImages(text, workdir)
	if len(paths) == 0 {
		return
	}
	cols, rows := chatImageColsRows(w)
	if block := renderChatImages(paths, shown, cols, rows); block != "" {
		fmt.Fprintln(w, strings.TrimPrefix(block, "\n"))
	}
}

type transcriptImage struct {
	path string
	data string
}

func transcriptImages(dir string) []transcriptImage {
	b, err := os.ReadFile(filepath.Join(dir, "transcript.json"))
	if err != nil {
		return nil
	}
	var items []struct {
		Parts []struct {
			Type string `json:"type"`
			Path string `json:"path"`
			Data string `json:"data"`
		} `json:"parts"`
	}
	if json.Unmarshal(b, &items) != nil {
		return nil
	}
	var out []transcriptImage
	for _, it := range items {
		for _, p := range it.Parts {
			if p.Type == "image" && (p.Path != "" || p.Data != "") {
				out = append(out, transcriptImage{path: p.Path, data: p.Data})
			}
		}
	}
	return out
}

func transcriptImageKey(img transcriptImage, workdir string) string {
	if img.path != "" {
		return imagePathFromArg(img.path, workdir)
	}
	h := sha256.Sum256([]byte(img.data))
	return fmt.Sprintf("data:%x", h[:8])
}

// processTranscriptImages shows (and marks) image parts in the transcript.
// With show=false it only marks them as already seen.
func processTranscriptImages(dir, workdir string, shown map[string]bool, show bool) {
	for _, img := range transcriptImages(dir) {
		key := transcriptImageKey(img, workdir)
		if shown[key] {
			continue
		}
		shown[key] = true
		if !show || !isTTY(os.Stderr) {
			continue
		}
		path := img.path
		var tmp string
		if path == "" {
			raw, err := base64.StdEncoding.DecodeString(img.data)
			if err != nil {
				continue
			}
			f, err := os.CreateTemp("", "nobrain-img-*")
			if err != nil {
				continue
			}
			tmp = f.Name()
			_, werr := f.Write(raw)
			f.Close()
			if werr != nil {
				os.Remove(tmp)
				continue
			}
			path = tmp
		}
		full := imagePathFromArg(path, workdir)
		cols, rows := chatImageColsRows(os.Stderr)
		if block := renderChatImages([]string{full}, nil, cols, rows); block != "" {
			fmt.Fprintln(os.Stderr, strings.TrimPrefix(block, "\n"))
		}
		if tmp != "" {
			os.Remove(tmp)
		}
	}
}
