// Package s3 talks to an S3-compatible bucket, such as R2, with AWS
// Signature Version 4. Nodes only GET; CI also lists, puts and deletes.
package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrNotFound is a missing object, such as a pointer CI hasn't published yet.
var ErrNotFound = errors.New("not found")

// Client reads from one bucket. Region is "auto" for R2.
type Client struct {
	Endpoint, Bucket, Region string
	AccessKey, SecretKey     string
	HTTP                     *http.Client
}

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// Get returns the object at key, at most limit bytes.
func (c *Client) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	body, err := c.get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", key, limit)
	}
	return b, nil
}

// GetFile writes the object at key, at most limit bytes, to path without
// holding it in memory, so a runner can fetch many large objects at once.
// It writes a temporary file beside path and renames it into place, so path
// never holds part of an object.
func (c *Client) GetFile(ctx context.Context, key string, limit int64, path string) error {
	body, err := c.get(ctx, key)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if n > limit {
		return fmt.Errorf("%s: larger than %d bytes", key, limit)
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// get opens the object at key. The caller closes the body.
func (c *Client) get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := c.do(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	if err := check(resp, key); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// GetRange returns n bytes of the object at key from offset off, for
// reading a few records of a large file. It fails unless the bucket returns
// exactly that range.
func (c *Client) GetRange(ctx context.Context, key string, off, n int64) ([]byte, error) {
	if off < 0 || n <= 0 {
		return nil, fmt.Errorf("%s: bad range %d+%d", key, off, n)
	}
	h := http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", off, off+n-1)}}
	resp, err := c.do(ctx, http.MethodGet, key, nil, h, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	if err := check(resp, key); err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("%s: asked for bytes %d to %d, got %s", key, off, off+n-1, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != n {
		return nil, fmt.Errorf("%s: asked for %d bytes from %d, got %d", key, n, off, len(b))
	}
	return b, nil
}

// Put writes body to key, replacing what was there.
func (c *Client) Put(ctx context.Context, key string, body []byte) error {
	resp, err := c.do(ctx, http.MethodPut, key, nil, nil, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return check(resp, key)
}

// Object is one entry of a listing. ETag is the hex MD5 of the body for
// objects written with a single Put.
type Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
}

// Delete removes keys, 1,000 per request. A key already gone counts as
// removed.
func (c *Client) Delete(ctx context.Context, keys []string) error {
	type object struct {
		Key string
	}
	for len(keys) > 0 {
		n := min(len(keys), 1000)
		req := struct {
			XMLName xml.Name `xml:"Delete"`
			Quiet   bool
			Object  []object
		}{Quiet: true}
		for _, k := range keys[:n] {
			req.Object = append(req.Object, object{k})
		}
		body, err := xml.Marshal(req)
		if err != nil {
			return err
		}
		// S3 requires a body checksum on a multi-object delete.
		sum := md5.Sum(body)
		h := http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}, "Content-Type": {"application/xml"}}
		resp, err := c.do(ctx, http.MethodPost, "", url.Values{"delete": {""}}, h, body)
		if err != nil {
			return err
		}
		var res struct {
			Error []struct{ Key, Code, Message string }
		}
		err = check(resp, "delete")
		if err == nil {
			err = xml.NewDecoder(resp.Body).Decode(&res)
		}
		resp.Body.Close()
		if err != nil {
			return err
		}
		if len(res.Error) > 0 {
			e := res.Error[0]
			return fmt.Errorf("delete %s: %s: %s (and %d more)", e.Key, e.Code, e.Message, len(res.Error)-1)
		}
		keys = keys[n:]
	}
	return nil
}

// List returns every object whose key starts with prefix.
func (c *Client) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := c.do(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Contents []struct {
				Key          string
				Size         int64
				ETag         string
				LastModified time.Time
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		err = check(resp, prefix)
		if err == nil {
			err = xml.NewDecoder(resp.Body).Decode(&page)
		}
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			out = append(out, Object{Key: o.Key, Size: o.Size, ETag: strings.Trim(o.ETag, `"`), LastModified: o.LastModified})
		}
		if !page.IsTruncated {
			return out, nil
		}
		token = page.NextContinuationToken
	}
}

// retryDelay is the wait before the first retry; each later one doubles it,
// up to maxRetryDelay.
var retryDelay = time.Second

const (
	maxRetries    = 7
	maxRetryDelay = 30 * time.Second
)

// do sends a signed request for key, or for the bucket itself when key is
// empty. R2 returns 500s, sometimes for several seconds in a row, which
// shouldn't fail a whole deploy, so a network error, 429 or 5xx is retried
// up to maxRetries times with jittered backoff, about 90 seconds in all.
// Every request here is idempotent.
func (c *Client) do(ctx context.Context, method, key string, query url.Values, header http.Header, body []byte) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := c.send(ctx, method, key, query, header, body)
		transient := err != nil || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !transient || attempt == maxRetries || ctx.Err() != nil {
			return resp, err
		}
		if resp != nil {
			resp.Body.Close()
		}
		d := min(retryDelay<<attempt, maxRetryDelay)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d/2 + rand.N(d)):
		}
	}
}

func (c *Client) send(ctx context.Context, method, key string, query url.Values, header http.Header, body []byte) (*http.Response, error) {
	u, err := url.Parse(strings.TrimRight(c.Endpoint, "/"))
	if err != nil {
		return nil, err
	}
	path := "/" + escape(c.Bucket)
	if key != "" {
		path += "/" + escape(key)
	}
	qs := canonicalQuery(query)
	target := u.Scheme + "://" + u.Host + path
	if qs != "" {
		target += "?" + qs
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body == nil {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	for k, v := range header {
		req.Header[k] = v
	}
	c.sign(req, u.Host, path, qs, body, time.Now().UTC())
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	return hc.Do(req)
}

// check turns a non-2xx response into an error. The error body is S3's XML
// message; it never holds the key.
func check(resp *http.Response, what string) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return fmt.Errorf("%s: %s: %s", what, resp.Status, strings.TrimSpace(string(msg)))
}

func (c *Client) sign(req *http.Request, host, path, query string, body []byte, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	payload := emptySHA256
	if len(body) > 0 {
		h := sha256.Sum256(body)
		payload = hex.EncodeToString(h[:])
	}
	req.Header.Set("x-amz-content-sha256", payload)
	req.Header.Set("x-amz-date", amzDate)
	signed := "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{
		req.Method, path, query,
		"host:" + host, "x-amz-content-sha256:" + payload, "x-amz-date:" + amzDate, "",
		signed, payload,
	}, "\n")
	scope := day + "/" + c.Region + "/s3/aws4_request"
	h := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(h[:])
	k := mac([]byte("AWS4"+c.SecretKey), day)
	k = mac(k, c.Region)
	k = mac(k, "s3")
	k = mac(k, "aws4_request")
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		c.AccessKey, scope, signed, hex.EncodeToString(mac(k, toSign))))
}

// canonicalQuery sorts and encodes query parameters as SigV4 requires,
// which also encodes slashes.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, strings.ReplaceAll(escape(k), "/", "%2F")+"="+strings.ReplaceAll(escape(v), "/", "%2F"))
		}
	}
	return strings.Join(parts, "&")
}

func mac(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// escape URI-encodes a key as SigV4 requires: everything but unreserved
// characters and the slashes between segments.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte("-_.~/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
