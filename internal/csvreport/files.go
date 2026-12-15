// Package csvreport writes CSV exports and their standalone HTML viewers.
package csvreport

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"stiletto/pkg/sdk"
)

func IsCSV(path string) bool      { return strings.EqualFold(filepath.Ext(path), ".csv") }
func HTMLPath(path string) string { return strings.TrimSuffix(path, filepath.Ext(path)) + ".html" }

type Records func(func(sdk.Record) error) error

// Export stages both files from one snapshot. Rendering reads the staged CSV
// so quoting, missing values and column order are identical in both outputs.
func Export(ctx context.Context, path string, fields []string, visit Records, assets fs.FS) error {
	return ExportReport(ctx, path, fields, visit, assets, nil, nil)
}

// Sidecars are staged and rolled back together with the CSV and viewer.
type Sidecars map[string]func(io.Writer) error

func ExportReport(ctx context.Context, path string, fields []string, visit Records, assets fs.FS, report any, extra Sidecars) error {
	if !IsCSV(path) {
		return fmt.Errorf("CSV output needs a .csv filename")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".stiletto-export-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	csvFile := filepath.Join(tmp, "records.csv")
	if err = writeFile(csvFile, func(w io.Writer) error { return writeCSV(ctx, w, tmp, fields, visit) }); err != nil {
		return err
	}
	htmlFile := filepath.Join(tmp, "viewer.html")
	if err = generate(ctx, csvFile, filepath.Base(path), htmlFile, assets, report); err != nil {
		return err
	}
	staged := []string{csvFile, htmlFile}
	paths := []string{path, HTMLPath(path)}
	for dst, write := range extra {
		f := filepath.Join(tmp, fmt.Sprintf("extra-%d", len(paths)))
		if err = writeFile(f, write); err != nil {
			return err
		}
		staged = append(staged, f)
		paths = append(paths, dst)
	}
	return withDirLock(dir, func() error {
		backups := make([]string, len(paths))
		for i, dst := range paths {
			if err := regularOrMissing(dst); err != nil {
				return err
			}
			backup := filepath.Join(tmp, fmt.Sprintf("previous-%d", i))
			if err := os.Link(dst, backup); err == nil {
				backups[i] = backup
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for i, dst := range paths {
			if err := os.Rename(staged[i], dst); err != nil {
				for j := i - 1; j >= 0; j-- {
					if backups[j] != "" {
						err = errors.Join(err, os.Rename(backups[j], paths[j]))
					} else {
						err = errors.Join(err, os.Remove(paths[j]))
					}
				}
				return err
			}
		}
		return nil
	})
}

// View regenerates only the HTML sidecar for an existing CSV.
func View(ctx context.Context, path string, assets fs.FS) error {
	if !IsCSV(path) {
		return fmt.Errorf("view expects a .csv file")
	}
	dir := filepath.Dir(path)
	return withDirLock(dir, func() error {
		dest := HTMLPath(path)
		if err := regularOrMissing(dest); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(dir, ".stiletto-view-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		staged := filepath.Join(tmp, "viewer.html")
		if err = generate(ctx, path, filepath.Base(path), staged, assets, nil); err != nil {
			return err
		}
		return os.Rename(staged, dest)
	})
}

func regularOrMissing(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular output file at %s", path)
	}
	return nil
}

func withDirLock(dir string, action func() error) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return action()
}

func writeFile(path string, write func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Stage each row once so optional columns can first appear late in a snapshot.
func writeCSV(ctx context.Context, out io.Writer, dir string, fields []string, visit Records) error {
	stage, err := os.CreateTemp(dir, "rows-*")
	if err != nil {
		return err
	}
	defer stage.Close()
	buf := bufio.NewWriter(stage)
	enc := json.NewEncoder(buf)
	type row struct {
		Source string
		Cells  map[string]string
	}
	columns := map[string]bool{}
	for _, name := range fields {
		columns[name] = true
	}
	err = visit(func(r sdk.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		cells := make(map[string]string, len(r.Fields))
		for name, value := range r.Fields {
			columns[name] = true
			switch v := value.(type) {
			case nil:
			case string:
				cells[name] = v
			default:
				data, err := json.Marshal(v)
				if err != nil {
					return err
				}
				cells[name] = string(data)
			}
		}
		return enc.Encode(row{r.URL, cells})
	})
	if err != nil {
		return err
	}
	if err = buf.Flush(); err != nil {
		return err
	}
	if _, err = stage.Seek(0, io.SeekStart); err != nil {
		return err
	}
	names := make([]string, 0, len(columns)+1)
	for name := range columns {
		names = append(names, name)
	}
	sort.Strings(names)
	source := "source_url"
	for columns[source] {
		source = "_" + source
	}
	cw := csv.NewWriter(out)
	if err := cw.Write(append(names, source)); err != nil {
		return err
	}
	dec := json.NewDecoder(stage)
	values := make([]string, len(names)+1)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var r row
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		for i, name := range names {
			values[i] = r.Cells[name]
		}
		values[len(names)] = r.Source
		if err := cw.Write(values); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
