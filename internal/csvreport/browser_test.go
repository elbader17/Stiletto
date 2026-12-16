package csvreport

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestBrowserViewer(t *testing.T) {
	if os.Getenv("STILETTO_TEST_BROWSER") == "" {
		t.Skip("set STILETTO_TEST_BROWSER to exercise installed Chromium")
	}
	path := filepath.Join(t.TempDir(), "catalog #1.csv")
	const pixel = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	csv := "title,price,image_url,description,a,b,c,d,e,f\n" +
		"First,20,\"" + pixel + "\",<b>plain text</b>,,,,,,hidden value\n" +
		"Second,3,,Other,,,,,,\n"
	if err := os.WriteFile(path, []byte(csv), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := View(ctx, path, assets); err != nil {
		t.Fatal(err)
	}
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	if bin := os.Getenv("CHROME_BIN"); bin != "" {
		opts = append(opts, chromedp.ExecPath(bin))
	}
	alloc, stop := chromedp.NewExecAllocator(ctx, opts...)
	defer stop()
	browser, closeBrowser := chromedp.NewContext(alloc)
	defer closeBrowser()
	location := url.URL{Scheme: "file", Path: HTMLPath(path)}
	check := func(expression string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var ok bool
			if err := chromedp.Evaluate(expression, &ok).Do(ctx); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("viewer assertion failed: %s", expression)
			}
			return nil
		})
	}
	click := func(selector string) chromedp.Action {
		return chromedp.Click(selector, chromedp.ByQuery)
	}
	if err := chromedp.Run(browser,
		chromedp.EmulateViewport(1280, 850),
		chromedp.Navigate(location.String()),
		check(`document.querySelectorAll('#columns [data-index]').length === 7`),
		click("#choose"), click("#all"), click("#choose"),
		check(`document.querySelectorAll('#columns [data-index]').length === 10`),
		click("th[title=price] button"),
		check(`document.querySelector('#body .primary').textContent === 'Second'`),
		chromedp.SendKeys("#search", "hidden value", chromedp.ByQuery),
		check(`document.querySelectorAll('#body tr').length === 1`),
		click("#body .row-end button"),
		check(`document.querySelector('#record-values').textContent.includes('<b>plain text</b>') && !document.querySelector('#record-values b')`),
		click("#dismiss"), click("[data-view=gallery]"), click("#gallery .thumb"),
		check(`document.querySelector('#preview').open && document.querySelector('#preview-title').textContent === 'First'`),
		click("#close"), click("[data-view=records]"),
		chromedp.EmulateViewport(375, 812),
		chromedp.WaitVisible(".mobile-record", chromedp.ByQuery),
		check(`document.documentElement.scrollWidth <= innerWidth && document.querySelector('#records').scrollWidth <= document.querySelector('#records').clientWidth`),
		click(".mobile-record .card-title"),
		check(`document.querySelectorAll('#record-values dt').length === 10`),
	); err != nil {
		t.Fatal(err)
	}
}
