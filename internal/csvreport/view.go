package csvreport

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

//go:embed viewer.html
var layout string

//go:embed viewer.css
var css string

//go:embed viewer.js
var script string

var page = template.Must(template.New("viewer").Parse(layout))

func generate(ctx context.Context, input, name, output string, assets fs.FS, report any) error {
	file, err := os.Open(input)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	if prefix, _ := reader.Peek(3); bytes.Equal(prefix, []byte{0xef, 0xbb, 0xbf}) {
		_, _ = reader.Discard(3)
	}
	records := csv.NewReader(reader)
	header, err := records.Read()
	if errors.Is(err, io.EOF) {
		header = []string{}
	} else if err != nil {
		return fmt.Errorf("CSV header: %w", err)
	}
	logo, err := fs.ReadFile(assets, "stiletto-logo.jpeg")
	if err != nil {
		return err
	}
	title := strings.Join(strings.FieldsFunc(strings.TrimSuffix(name, filepath.Ext(name)), func(r rune) bool { return r == '_' || r == '-' }), " ")
	if title == "" {
		title = "CSV export"
	}
	return writeFile(output, func(w io.Writer) error {
		buf := bufio.NewWriter(w)
		args := struct {
			Report            any
			Title, File, Link string
			Logo              template.URL
			Styles            template.CSS
			Header            []string
		}{
			Report: report, Title: title, File: name, Link: "./" + url.PathEscape(name),
			Logo:   template.URL("data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(logo)),
			Styles: template.CSS(css), Header: header,
		}
		if err := page.Execute(buf, args); err != nil {
			return err
		}
		if _, err := io.WriteString(buf, "<script type=\"application/json\" id=\"rows\">["); err != nil {
			return err
		}
		// encoding/json escapes HTML delimiters, including closing script tags in cells.
		enc := json.NewEncoder(buf)
		for i := 0; ; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			cells, err := records.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("CSV row %d: %w", i+2, err)
			}
			if i > 0 {
				if err = buf.WriteByte(','); err != nil {
					return err
				}
			}
			if err = enc.Encode(cells); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(buf, "]</script>\n<script>\n"+script+"\n</script>\n</body></html>\n"); err != nil {
			return err
		}
		return buf.Flush()
	})
}
