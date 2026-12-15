// Package publish delivers committed snapshots and change events outside the crawl transaction.
package publish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/parquet-go/parquet-go"
	"github.com/segmentio/kafka-go"
	"golang.org/x/oauth2/google"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

type parquetRecord struct {
	Status     string `parquet:"status"`
	Change     string `parquet:"change"`
	Provenance string `parquet:"provenance,json"`
	Key        string `parquet:"key"`
	URL        string `parquet:"url"`
	Spider     string `parquet:"spider"`
	Scope      string `parquet:"scope"`
	Egress     string `parquet:"egress"`
	BodyHash   string `parquet:"body_hash"`
	Fields     string `parquet:"fields,json"`
}

func Snapshot(ctx context.Context, db *store.DB, w io.Writer, format string) error {
	if format == "jsonl" {
		return db.Records(ctx, w)
	}
	if format != "parquet" {
		return fmt.Errorf("unknown snapshot format %q", format)
	}
	writer := parquet.NewGenericWriter[parquetRecord](w, parquet.MaxRowsPerRowGroup(2048))
	e := db.EachRecord(ctx, func(r sdk.Record) error {
		data, e := json.Marshal(r.Fields)
		if e != nil {
			return e
		}
		evidence, err := json.Marshal(r.Provenance)
		if err != nil {
			return err
		}
		_, e = writer.Write([]parquetRecord{{r.Status, r.Change, string(evidence), r.Key, r.URL, r.Spider, r.Scope, r.Egress, r.BodyHash, string(data)}})
		return e
	})
	if e != nil {
		return e
	}
	return writer.Close()
}

// Object replaces an entire snapshot. Each upload uses one fully written, seekable file.
func Object(ctx context.Context, db *store.DB, destination, format string) error {
	u, e := url.Parse(destination)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(u.Path) < 2 {
		return fmt.Errorf("expected s3://bucket/key or gs://bucket/key")
	}
	if u.Scheme != "s3" && u.Scheme != "gs" {
		return fmt.Errorf("unsupported object storage scheme")
	}
	f, e := os.CreateTemp("", "stiletto-snapshot-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = Snapshot(ctx, db, f, format); e != nil {
		return e
	}
	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return e
	}
	media := "application/x-ndjson"
	if format == "parquet" {
		media = "application/vnd.apache.parquet"
	}
	key := strings.TrimPrefix(u.Path, "/")
	if u.Scheme == "s3" {
		cfg, e := config.LoadDefaultConfig(ctx)
		if e != nil {
			return e
		}
		client := s3.NewFromConfig(cfg, func(o *s3.Options) {
			if os.Getenv("AWS_ENDPOINT_URL_S3") != "" {
				o.UsePathStyle = true
			}
		})
		_, e = client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(u.Host), Key: aws.String(key), Body: f, ContentType: aws.String(media)})
		return e
	}
	client, e := google.DefaultClient(ctx, "https://www.googleapis.com/auth/devstorage.read_write")
	if e != nil {
		return e
	}
	target := "https://storage.googleapis.com/upload/storage/v1/b/" + url.PathEscape(u.Host) + "/o?" + url.Values{"uploadType": {"media"}, "name": {key}}.Encode()
	req, e := http.NewRequestWithContext(ctx, "POST", target, f)
	if e != nil {
		return e
	}
	req.Header.Set("Content-Type", media)
	res, e := client.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("GCS returned %s", res.Status)
	}
	return nil
}

// Changes publishes the durable change log. The event ID is stable across retries;
// consumers can also deduplicate a delivery interrupted between acknowledgement and checkpoint.
func Changes(ctx context.Context, db *store.DB, dest string) error {
	u, e := url.Parse(dest)
	if e != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("invalid change destination")
	}
	send := func(context.Context, string, []byte) error { return fmt.Errorf("unsupported change destination") }
	switch u.Scheme {
	case "https", "http":
		if u.Scheme == "http" && u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1" {
			return fmt.Errorf("remote webhook requires HTTPS")
		}
		client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		send = func(ctx context.Context, id string, b []byte) error {
			req, e := http.NewRequestWithContext(ctx, "POST", dest, bytes.NewReader(b))
			if e != nil {
				return e
			}
			req.Header.Set("Idempotency-Key", id)
			req.Header.Set("Content-Type", "application/json")
			if token := os.Getenv("STILETTO_WEBHOOK_TOKEN"); token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			res, e := client.Do(req)
			if e != nil {
				return e
			}
			defer res.Body.Close()
			if res.StatusCode/100 != 2 {
				return fmt.Errorf("webhook returned %s", res.Status)
			}
			return nil
		}
	case "kafka":
		topic := strings.TrimPrefix(u.Path, "/")
		if topic == "" || filepath.Base(topic) != topic {
			return fmt.Errorf("Kafka topic required")
		}
		w := &kafka.Writer{Addr: kafka.TCP(u.Host), Topic: topic, RequiredAcks: kafka.RequireAll, Balancer: &kafka.Hash{}, BatchTimeout: time.Millisecond}
		defer w.Close()
		send = func(ctx context.Context, id string, b []byte) error {
			return w.WriteMessages(ctx, kafka.Message{Key: []byte(id), Value: b})
		}
	default:
		return fmt.Errorf("expected HTTPS webhook or kafka://broker/topic")
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(dest)))
	return db.Deliver(ctx, fingerprint, send)
}
