package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// R2StorageService generates AWS S3v4 presigned URLs for Cloudflare R2 without heavy SDK dependencies.
type R2StorageService struct {
	accountID string
	accessKey string
	secretKey string
	bucket    string
}

func NewR2StorageService(accountID, accessKey, secretKey, bucket string) *R2StorageService {
	return &R2StorageService{
		accountID: strings.TrimSpace(accountID),
		accessKey: strings.TrimSpace(accessKey),
		secretKey: strings.TrimSpace(secretKey),
		bucket:    strings.TrimSpace(bucket),
	}
}

func (s *R2StorageService) IsConfigured() bool {
	return s.accountID != "" && s.accessKey != "" && s.secretKey != "" && s.bucket != ""
}

func (s *R2StorageService) PresignURL(method, objectKey string, expires time.Duration) (string, error) {
	if !s.IsConfigured() {
		return "", fmt.Errorf("cloudflare R2 is not configured")
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	host := fmt.Sprintf("%s.r2.cloudflarestorage.com", s.accountID)
	canonicalURI := fmt.Sprintf("/%s/%s", s.bucket, strings.TrimLeft(objectKey, "/"))
	credentialScope := fmt.Sprintf("%s/auto/s3/aws4_request", dateStamp)

	params := url.Values{}
	params.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	params.Set("X-Amz-Credential", fmt.Sprintf("%s/%s", s.accessKey, credentialScope))
	params.Set("X-Amz-Date", amzDate)
	params.Set("X-Amz-Expires", fmt.Sprintf("%d", int(expires.Seconds())))
	params.Set("X-Amz-SignedHeaders", "host")

	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var queryParts []string
	for _, k := range keys {
		queryParts = append(queryParts, url.QueryEscape(k)+"="+url.QueryEscape(params.Get(k)))
	}
	canonicalQuery := strings.Join(queryParts, "&")

	canonicalHeaders := fmt.Sprintf("host:%s\n", host)
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	hash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hex.EncodeToString(hash[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, "auto")
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	return fmt.Sprintf("https://%s%s?%s&X-Amz-Signature=%s", host, canonicalURI, canonicalQuery, signature), nil
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}
