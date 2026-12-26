package middleware

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type rateBucket struct {
	count     int
	resetTime time.Time
}

// RateLimitByIP enforces a lightweight per-IP fixed-window rate limit with lazy eviction.
func RateLimitByIP(maxRequests int, window time.Duration) gin.HandlerFunc {
	return RateLimitByIPWithRedis(maxRequests, window, "")
}

// RateLimitByIPWithRedis enforces a per-IP fixed-window rate limit backed by Redis when configured,
// falling back to an in-memory bucket if Redis is unset or unreachable.
func RateLimitByIPWithRedis(maxRequests int, window time.Duration, redisURL string) gin.HandlerFunc {
	var mu sync.Mutex
	buckets := make(map[string]*rateBucket)
	nextCleanup := time.Now().Add(window)
	windowSec := int(window.Seconds())
	if windowSec < 1 {
		windowSec = 60
	}

	return func(c *gin.Context) {
		ip := c.ClientIP()

		if strings.TrimSpace(redisURL) != "" {
			if count, err := redisIncrWindow(redisURL, "rl:ip:"+ip, windowSec); err == nil {
				if count > maxRequests {
					c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
						"error": "too many requests, please try again shortly",
					})
					return
				}
				c.Next()
				return
			}
		}

		now := time.Now()
		mu.Lock()
		if now.After(nextCleanup) || len(buckets) > 4096 {
			for k, v := range buckets {
				if now.After(v.resetTime) {
					delete(buckets, k)
				}
			}
			nextCleanup = now.Add(window)
		}

		b, exists := buckets[ip]
		if !exists || now.After(b.resetTime) {
			b = &rateBucket{count: 0, resetTime: now.Add(window)}
			buckets[ip] = b
		}
		b.count++
		current := b.count
		mu.Unlock()

		if current > maxRequests {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": "too many requests, please try again shortly",
			})
			return
		}
		c.Next()
	}
}

func redisIncrWindow(rawURL, key string, windowSec int) (int, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return 0, fmt.Errorf("invalid redis url")
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":6379"
	}

	var conn net.Conn
	dialer := &net.Dialer{Timeout: 800 * time.Millisecond}
	if u.Scheme == "rediss" {
		conn, err = tls.DialWithDialer(dialer, "tcp", host, &tls.Config{MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.Dial("tcp", host)
	}
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1 * time.Second))

	reader := bufio.NewReader(conn)
	if u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			if _, err := fmt.Fprintf(conn, "*2\r\n$4\r\nAUTH\r\n$%d\r\n%s\r\n", len(pw), pw); err != nil {
				return 0, err
			}
			if _, err := reader.ReadString('\n'); err != nil {
				return 0, err
			}
		}
	}

	if _, err := fmt.Fprintf(conn, "*2\r\n$4\r\nINCR\r\n$%d\r\n%s\r\n", len(key), key); err != nil {
		return 0, err
	}
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ":") {
		return 0, fmt.Errorf("unexpected redis incr response")
	}
	count, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return 0, err
	}
	if count == 1 {
		ttlStr := strconv.Itoa(windowSec)
		_, _ = fmt.Fprintf(conn, "*3\r\n$6\r\nEXPIRE\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n", len(key), key, len(ttlStr), ttlStr)
		_, _ = reader.ReadString('\n')
	}
	return count, nil
}
