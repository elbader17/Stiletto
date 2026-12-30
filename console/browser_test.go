package main

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func requireBrowser(t *testing.T) {
	t.Helper()
	if os.Getenv("STILETTO_TEST_BROWSER") == "" && os.Getenv("CHROME_BIN") == "" {
		t.Skip("run make browser to exercise installed Chromium")
	}
}

// Use the embedded console and sample site with an isolated state and no providers.
func TestBrowserConsole(t *testing.T) {
	requireBrowser(t)
	_, srv := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	if bin := os.Getenv("CHROME_BIN"); bin != "" {
		opts = append(opts, chromedp.ExecPath(bin))
	}
	alloc, stop := chromedp.NewExecAllocator(ctx, opts...)
	defer stop()
	browser, closeBrowser := chromedp.NewContext(alloc)
	defer closeBrowser()
	check := func(expression string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			var ok bool
			if err := chromedp.Evaluate(expression, &ok).Do(ctx); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("console assertion failed: %s", expression)
			}
			return nil
		})
	}
	click := func(selector string) chromedp.Action {
		return chromedp.Click(selector, chromedp.ByQuery)
	}
	if err := chromedp.Run(browser,
		chromedp.EmulateViewport(1366, 850),
		chromedp.Navigate(srv.URL),
		chromedp.WaitVisible("#connection.ok", chromedp.ByQuery),
		check(`document.documentElement.lang === 'en' && document.querySelector('#demo').innerText === 'Try the example'`),
		click("#demo"),
		chromedp.WaitVisible("#state.ok, #state.error", chromedp.ByQuery),
		check(`document.querySelector('#state').innerText === 'Completed' && document.querySelectorAll('#rows tbody tr').length === 8`),
		click("#rows tbody tr"),
		check(`document.querySelector('#modal').innerText.includes('Mechanical keyboard') && document.querySelector('#modal').innerText.includes('CSS · h2')`),
		click("#modal .close"), click("#json"),
		check(`JSON.parse(document.querySelector('#rows pre').textContent)[7].title === 'Laptop stand'`),
		click("#table"), click("#history"),
		check(`document.querySelector('#modal').innerText.includes('Completed · 8 records')`),
		click("#modal .close"),
		chromedp.EmulateViewport(390, 844),
		check(`document.documentElement.scrollWidth <= innerWidth`),
		click("#settings"),
		check(`document.querySelector('#modal').innerText.includes('Source discovery') && document.querySelector('#brain').value === 'off'`),
	); err != nil {
		t.Fatal(err)
	}
}
