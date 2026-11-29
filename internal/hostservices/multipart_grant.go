package hostservices

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
)

const multipartSizeHeader = "X-Amz-Mp-Object-Size"

// CompleteMultipartUpload creates a new version even when its parts were
// uploaded on an earlier day. S3 verifies the signed expected size before
// creating the object. A client may supply it; otherwise resolve its part
// numbers through locally funded ListParts calls, including after a restart.
func (p *Proxy) completedSize(r *http.Request, app App, req *s3Request, parts []byte, creds aws.Credentials) (int64, error) {
	if raw := r.Header.Get(multipartSizeHeader); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 || n > app.Limits.MaxObjectBytes {
			return 0, errors.New("invalid completed object size")
		}
		return n, nil
	}
	var complete struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []struct {
			Number int `xml:"PartNumber"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(parts, &complete); err != nil || len(complete.Parts) == 0 || len(complete.Parts) > 10000 {
		return 0, errors.New("invalid completed parts")
	}
	wanted := map[int]bool{}
	for _, part := range complete.Parts {
		if part.Number < 1 || part.Number > 10000 || wanted[part.Number] {
			return 0, errors.New("invalid completed part number")
		}
		wanted[part.Number] = true
	}
	var sum int64
	marker := 0
	for len(wanted) > 0 {
		in := r.Clone(r.Context())
		in.Method = http.MethodGet
		in.Header = make(http.Header)
		q := [][2]string{{"uploadId", req.upload}, {"max-parts", "1000"}}
		if marker != 0 {
			q = append(q, [2]string{"part-number-marker", strconv.Itoa(marker)})
		}
		out, err := p.Upstream.build(r.Context(), in, &s3Request{key: req.key, query: q}, &payload{hash: emptySHA256}, app.Bucket, app.Region, creds, p.now())
		if err != nil {
			return 0, err
		}
		resp, err := p.exchange(out, app, OpListObjectsV2, 1<<20)
		if err != nil {
			return 0, err
		}
		var page struct {
			XMLName   xml.Name `xml:"ListPartsResult"`
			Truncated bool     `xml:"IsTruncated"`
			Next      int      `xml:"NextPartNumberMarker"`
			Parts     []struct {
				Number int   `xml:"PartNumber"`
				Size   int64 `xml:"Size"`
			} `xml:"Part"`
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 || err != nil || len(raw) > 1<<20 || xml.Unmarshal(raw, &page) != nil {
			return 0, errors.New("could not verify completed parts")
		}
		for _, part := range page.Parts {
			if wanted[part.Number] {
				if part.Size < 0 || part.Size > app.Limits.MaxObjectBytes-sum {
					return 0, errors.New("completed object exceeds limit")
				}
				sum += part.Size
				delete(wanted, part.Number)
			}
		}
		if len(wanted) == 0 {
			break
		}
		if !page.Truncated || page.Next <= marker || page.Next > 10000 {
			return 0, errors.New("missing completed part")
		}
		marker = page.Next
	}
	return sum, nil
}
