package photo

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/image/draw"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

type Entry struct {
	Key        string `json:"key"`
	Field      string `json:"field"`
	URL        string `json:"url"`
	Path       string `json:"path"`
	Digest     string `json:"sha256"`
	ObservedAt string `json:"observed_at"`
}

type Bundle struct {
	Collection *Stats            `json:"collection,omitempty"`
	Images     []Entry           `json:"images"`
	Thumbnails map[string]string `json:"thumbnails"`
}

func (b *Bundle) Localize(ctx context.Context, s spec.Spec, db *store.DB, dir string, r *sdk.Record) error {
	o := s.Assets.Images
	if b.Thumbnails == nil {
		b.Thumbnails = map[string]string{}
	}
	allowed := s.Allowed()
	for _, field := range fields(s) {
		sources := urls(*r, field)
		delete(r.Fields, field)
		if r.NoImages {
			continue
		}
		var local []string
		for _, u := range sources {
			if !allowed.Allows(u) {
				continue
			}
			p, err := db.Photo(ctx, u)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			stem := p.Digest
			if !o.Deduplicate {
				stem = store.Hash([]byte(r.Key + field + u + p.Digest))
			}
			name := stem + "." + p.Format
			path := "./" + o.Directory + "/" + name
			if err = put(dir, o.Directory, name, p.Body); err != nil {
				return err
			}
			if o.Thumbnails && b.Thumbnails[path] == "" {
				data, err := thumbnail(p.Body)
				if err != nil {
					return err
				}
				if err = put(dir, "thumbnails", stem+".jpg", data); err != nil {
					return err
				}
				b.Thumbnails[path] = "./thumbnails/" + stem + ".jpg"
			}
			local = append(local, path)
			b.Images = append(b.Images, Entry{r.Key, field, u, path, p.Digest, time.UnixMilli(p.Time).UTC().Format(time.RFC3339Nano)})
		}
		if len(local) == 1 && s.Fields[field].Type != "urls" {
			r.Fields[field] = local[0]
		} else if len(local) > 0 {
			r.Fields[field] = local
		}
	}
	return nil
}

func put(root, dir, name string, data []byte) error {
	folder := filepath.Join(root, dir)
	if err := os.Mkdir(folder, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(folder)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("expected a local image directory at %s", folder)
	}
	dest := filepath.Join(folder, name)
	f, err := os.CreateTemp(folder, ".photo-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Link(f.Name(), dest); errors.Is(err, os.ErrExist) {
		info, e := os.Lstat(dest)
		if e == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
			existing, e := os.ReadFile(dest)
			if e == nil && bytes.Equal(data, existing) {
				return nil
			}
		}
		return fmt.Errorf("unexpected file at %s", dest)
	}
	return err
}

func thumbnail(body []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if m := max(w, h); m > 320 {
		w = max(1, w*320/m)
		h = max(1, h*320/m)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85})
	return buf.Bytes(), err
}
