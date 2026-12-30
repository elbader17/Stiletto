package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"strconv"
	"strings"

	_ "golang.org/x/image/webp"
	"stiletto/internal/datascope"
	"stiletto/internal/extract"
	"stiletto/internal/politeness"
	"stiletto/pkg/sdk"
)

// Index hits are just hints. Only a public, decodable image can become a
// record. All measurements come from the current response.
func (a *attempts) livePhoto(ctx context.Context, raw string, g *politeness.Gateway) error {
	res, err := g.Fetch(ctx, sdk.Request{Task: sdk.Task{URL: raw, Kind: "image"}})
	if err != nil {
		return err
	}
	if datascope.Image(res.Status, res.Header, res.Body).Class != "Public" {
		return sdk.ErrDataScope
	}
	rules := strings.Join(res.Header.Values("X-Robots-Tag"), ",")
	if excluded(rules) || extract.Directives(rules)["noimageindex"] {
		return errWithdrawn
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	cfg, format, err := image.DecodeConfig(bytes.NewReader(res.Body))
	if err != nil || media != "image/"+format || cfg.Height <= 0 || cfg.Width <= 0 || cfg.Width > 16000000/cfg.Height {
		return errors.New("Invalid or oversized image.")
	}
	if min(cfg.Width, cfg.Height) < 128 {
		return errors.New("Skipped a small thumbnail.")
	}
	if _, _, err := image.Decode(bytes.NewReader(res.Body)); err != nil {
		return errors.New("The image is incomplete.")
	}
	row := record()
	field(row, "image_url", raw, "image", "URL")
	field(row, "width", strconv.Itoa(cfg.Width), "image", "width")
	field(row, "height", strconv.Itoa(cfg.Height), "image", "height")
	field(row, "format", format, "image", "format")
	a.publish(ctx, raw, media, "Image verified at the source", "Dimensions and format", []sdk.Record{row})
	return ctx.Err()
}
