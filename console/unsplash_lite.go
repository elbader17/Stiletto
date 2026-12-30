package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"stiletto/internal/guard"
	"stiletto/pkg/sdk"
)

// Unsplash publishes this download at https://unsplash.com/data/lite/latest.
// This is a fixed data source. Neither archive paths nor requests depend on
// input URLs. Read only the directory and the compressed photos table.
const liteArchive = "https://unsplash-datasets.s3.amazonaws.com/lite/latest/unsplash-research-dataset-lite-latest.zip"
const liteMedia = "text/tab-separated-values"
const directorySize = 64 << 10
const maxTableSize = 32 << 20

var errDataset = errors.New("invalid Unsplash Lite archive")

type liteTable struct {
	date    string
	columns map[string]int
	rows    [][]string
}

type zipWindow struct {
	ctx                    context.Context
	get                    sdk.Handler
	total, start, prefetch int64
	block                  []byte
	etag, date             string
}

func (w *zipWindow) load(offset, size int64) error {
	if size <= 0 || size > maxSitemapBytes || offset < -1 {
		return errDataset
	}
	interval := fmt.Sprintf("bytes=-%d", size)
	h := http.Header{}
	if offset >= 0 {
		if offset > w.total-size {
			return errDataset
		}
		interval = fmt.Sprintf("bytes=%d-%d", offset, offset+size-1)
		h.Set("If-Match", w.etag)
	}
	h.Set("Range", interval)
	h.Set("Accept-Encoding", "identity")
	r := sdk.Request{Task: sdk.Task{Kind: "dataset", URL: liteArchive}, Header: h, MaxBytes: size}
	res, err := w.get(w.ctx, r)
	if err != nil {
		return err
	}
	if res.Status != http.StatusPartialContent || guard.Detect(res.Status, res.Header, nil).Tier <= 2 || excluded(res.Header.Get("X-Robots-Tag")) {
		return errDataset
	}
	var start, end, total int64
	if n, _ := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total); n != 3 || total < 1 || total > 4<<30 || start < 0 || end >= total || end < start || end-start+1 != int64(len(res.Body)) || int64(len(res.Body)) > size {
		return errDataset
	}
	if offset < 0 {
		if end != total-1 || start != max(int64(0), total-size) {
			return errDataset
		}
		w.etag = res.Header.Get("ETag")
		if w.etag == "" {
			return errDataset
		}
		if at, e := http.ParseTime(res.Header.Get("Last-Modified")); e == nil {
			w.date = at.UTC().Format("2006-01-02")
		}
		w.total = total
	} else if start != offset || end != offset+size-1 || total != w.total || w.etag != res.Header.Get("ETag") {
		return errDataset
	}
	w.start, w.block = start, res.Body
	return nil
}

// Allow a single bounded read for the selected member after the directory.
// archive/zip requests the local header first, then the compressed data.
func (w *zipWindow) ReadAt(p []byte, off int64) (int, error) {
	if off >= 0 && off < w.start && w.prefetch > 0 {
		size := min(w.total-off, w.prefetch)
		w.prefetch = 0
		if err := w.load(off, size); err != nil {
			return 0, err
		}
	}
	if off < w.start || off >= w.start+int64(len(w.block)) {
		return 0, io.EOF
	}
	n := copy(p, w.block[off-w.start:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func readPhotoTable(ctx context.Context, get sdk.Handler) (*liteTable, error) {
	win := &zipWindow{ctx: ctx, get: get}
	if err := win.load(-1, directorySize); err != nil {
		return nil, err
	}
	z, err := zip.NewReader(win, win.total)
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if f.Name != "photos.tsv000" {
			continue
		}
		if f.UncompressedSize64 > maxTableSize || f.CompressedSize64 > maxSitemapBytes-65536 {
			return nil, errDataset
		}
		win.prefetch = int64(f.CompressedSize64) + 65536
		rc, e := f.Open()
		if e != nil {
			return nil, e
		}
		defer rc.Close()
		data, e := io.ReadAll(io.LimitReader(rc, maxTableSize+1))
		if e != nil || len(data) > maxTableSize {
			return nil, errDataset
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return parsePhotoTable(data, win.date)
	}
	return nil, errDataset
}

func parsePhotoTable(data []byte, date string) (*liteTable, error) {
	reader := csv.NewReader(bytes.NewReader(data))
	reader.Comma = '\t'
	header, err := reader.Read()
	if err != nil || len(header) > 128 {
		return nil, errDataset
	}
	table := &liteTable{date: date, columns: map[string]int{}}
	for i, h := range header {
		table.columns[h] = i
	}
	for _, h := range []string{"photo_id", "photo_url", "photo_image_url", "photo_submitted_at"} {
		if _, ok := table.columns[h]; !ok {
			return nil, errDataset
		}
	}
	for {
		row, e := reader.Read()
		if e == io.EOF {
			break
		}
		if e != nil || len(table.rows) >= 100000 {
			return nil, errDataset
		}
		table.rows = append(table.rows, row)
	}
	if len(table.rows) == 0 {
		return nil, errDataset
	}
	col := table.columns["photo_submitted_at"]
	sort.SliceStable(table.rows, func(i, j int) bool { return table.rows[i][col] > table.rows[j][col] })
	return table, nil
}

// Captions in the dataset are mainly English. Match the original term as
// well as common Spanish equivalents without sending searches elsewhere.
var photoTerms = map[string]string{
	"naturaleza": "nature", "paisaje": "landscape", "playa": "beach", "ciudad": "city",
	"montana": "mountain", "montanas": "mountains", "bosque": "forest", "mar": "sea",
	"cielo": "sky", "nieve": "snow", "lago": "lake", "atardecer": "sunset", "amanecer": "sunrise",
	"perro": "dog", "gato": "cat", "animales": "animals", "flores": "flowers", "moda": "fashion",
	"mujer": "woman", "hombre": "man", "ropa": "clothing", "calle": "street", "casa": "house",
	"comida": "food", "viajes": "travel", "arquitectura": "architecture", "auto": "car", "autos": "cars",
}

func (a *attempts) unsplashLite(ctx context.Context, q photoQuery) error {
	a.emit("info", "Downloading the Unsplash Lite photo table", nil)
	table, err := readPhotoTable(ctx, a.request)
	if err != nil {
		return err
	}
	a.emit("info", fmt.Sprintf("Unsplash Lite · %d photo records available", len(table.rows)), nil)
	alt := q
	if q.locale == "es" && q.words != "" {
		parts := strings.Fields(q.words)
		for i, part := range parts {
			if word := photoTerms[part]; word != "" {
				parts[i] = word
			}
		}
		alt.words = strings.Join(parts, " ")
		if alt.words != q.words {
			a.emit("info", "Also looking for “"+alt.words+"” in descriptions", nil)
		}
	}
	var rows []sdk.Record
	seen := map[string]bool{}
	for _, cols := range table.rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		get := func(k string) string {
			if i, ok := table.columns[k]; ok {
				return cols[i]
			}
			return ""
		}
		id := get("photo_id")
		if id == "" || seen[id] || get("photo_image_url") == "" || get("photo_url") == "" {
			continue
		}
		if q.id != "" && id != q.id {
			continue
		}
		if q.words != "" {
			values := []string{get("photo_description"), get("ai_description"), get("photo_location_country"), get("photo_location_city"), get("photo_location_name"), get("photographer_username")}
			if !q.matches(id, values...) && (q.words == alt.words || !alt.matches(id, values...)) {
				continue
			}
		}
		seen[id] = true
		row := record()
		put := func(name, k string) { field(row, name, get(k), "tsv", k) }
		put("photo_id", "photo_id")
		description := "photo_description"
		if get(description) == "" {
			description = "ai_description"
		}
		if a.job.Mode == "links" {
			put("href", "photo_url")
			put("text", description)
		} else {
			put("page_url", "photo_url")
			put("image_url", "photo_image_url")
			put("description", description)
			put("alt", "ai_description")
			put("width", "photo_width")
			put("height", "photo_height")
			put("aspect_ratio", "photo_aspect_ratio")
			put("created_at", "photo_submitted_at")
			put("views", "stats_views")
			put("downloads", "stats_downloads")
			put("location", "photo_location_name")
			put("country", "photo_location_country")
			put("city", "photo_location_city")
			for _, col := range []string{"exif_camera_make", "exif_camera_model", "exif_exposure_time", "exif_iso", "exif_focal_length", "exif_aperture_value"} {
				put(col, col)
			}
		}
		put("user_username", "photographer_username")
		field(row, "user_name", get("photographer_first_name")+" "+get("photographer_last_name"), "tsv", "photographer_first_name + photographer_last_name")
		field(row, "source", "Unsplash Lite", "dataset", "photos.tsv000")
		field(row, "dataset_date", table.date, "dataset", "Last-Modified")
		rows = append(rows, row)
		if len(rows) == maxRecords || q.id != "" {
			break
		}
	}
	label := "Unsplash Lite · official catalog"
	if table.date != "" {
		label += " · " + table.date
	}
	a.publish(ctx, "https://unsplash.com/data", liteMedia, label, "photos.tsv000", rows)
	return ctx.Err()
}
