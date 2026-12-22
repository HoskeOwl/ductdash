package icons

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxUpload is the size limit of a custom icon.
const MaxUpload = 512 << 10

// UploadError is a translation key: a rejection reason that can be shown to the user.
type UploadError string

func (e UploadError) Error() string { return string(e) }

// Rejection reasons.
const (
	ErrTooBig  = UploadError("The file is larger than 512 KB. Make it smaller and choose it again")
	ErrFormat  = UploadError("Only PNG, SVG, WebP, and ICO are supported")
	ErrContent = UploadError("The file contents do not match its extension")
	ErrEmpty   = UploadError("The file is empty")
)

// Prepare checks an uploaded file and returns the extension and the data to write.
// Only the extension is taken from the user's file name. SVG is returned sanitized.
func Prepare(filename string, data []byte) (ext string, out []byte, err error) {
	ext = strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".png", ".svg", ".webp", ".ico":
	default:
		return "", nil, ErrFormat
	}
	if len(data) == 0 {
		return "", nil, ErrEmpty
	}
	if len(data) > MaxUpload {
		return "", nil, ErrTooBig
	}
	ok := true
	switch ext {
	case ".png":
		ok = bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))
	case ".webp":
		ok = len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
	case ".ico":
		ok = bytes.HasPrefix(data, []byte{0, 0, 1, 0})
	case ".svg":
		if data, err = SanitizeSVG(data); err != nil {
			return "", nil, err
		}
	}
	if !ok {
		return "", nil, ErrContent
	}
	return ext, data, nil
}

// OwnName composes the name of a custom card icon.
func OwnName(cardID int64, ext string) string { return fmt.Sprintf("card-%d%s", cardID, ext) }

// Pending is an icon file written to disk but not put in place yet.
type Pending struct {
	tmp string
	dir Dir
}

// WriteTemp writes an icon to a temporary file next to the others. Its name does not match the name
// of a custom icon, so /icons/* does not serve it.
func (d Dir) WriteTemp(data []byte) (*Pending, error) {
	if err := os.MkdirAll(string(d), 0o750); err != nil {
		return nil, fmt.Errorf("icon directory: %w", err)
	}
	f, err := os.CreateTemp(string(d), ".upload-*")
	if err != nil {
		return nil, fmt.Errorf("writing icon: %w", err)
	}
	p := &Pending{tmp: f.Name(), dir: d}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		p.Discard()
		return nil, fmt.Errorf("writing icon: %w", err)
	}
	return p, nil
}

// Commit atomically puts the file in place of the icon name.
func (p *Pending) Commit(name string) error {
	dst, ok := p.dir.Path(name)
	if !ok {
		return fmt.Errorf("invalid icon name %q", name)
	}
	if err := os.Rename(p.tmp, dst); err != nil {
		return fmt.Errorf("writing icon: %w", err)
	}
	p.tmp = ""
	return nil
}

// Discard deletes the temporary file if it was not needed.
func (p *Pending) Discard() {
	if p.tmp != "" {
		_ = os.Remove(p.tmp)
	}
}

// Remove deletes a custom icon. A missing file is not an error.
func (d Dir) Remove(name string) error {
	p, ok := d.Path(name)
	if !ok {
		return nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("deleting icon: %w", err)
	}
	return nil
}

// Files returns the names of the custom icons on disk. The backup needs it.
func (d Dir) Files() ([]string, error) {
	entries, err := os.ReadDir(string(d))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing icons: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && IsOwnName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Size returns the size of a custom icon, or false if there is no file.
func (d Dir) Size(name string) (int64, bool) {
	p, ok := d.Path(name)
	if !ok {
		return 0, false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return 0, false
	}
	return st.Size(), true
}
