package main

import (
	"bytes"
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	packetsSent uint64
	bytesSent   uint64
)

func getLocalIPs() map[string]bool {
	local := map[string]bool{
		"127.0.0.1": true,
		"::1":       true,
		"0.0.0.0":   true,
	}

	// Discover primary outbound IPv4
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err == nil {
		localAddr := conn.LocalAddr().(*net.UDPAddr)
		local[localAddr.IP.String()] = true
		conn.Close()
	}

	// All interface addresses
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip != nil {
					local[ip.String()] = true
					// Also add without zone for IPv6
					if ip4 := ip.To4(); ip4 != nil {
						local[ip4.String()] = true
					}
				}
			}
		}
	}
	return local
}

func isLocalTarget(target string, localIPs map[string]bool) bool {
	// Strip brackets if IPv6
	target = strings.Trim(target, "[]")
	ip := net.ParseIP(target)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	return localIPs[ip.String()] || localIPs[target]
}

func randomPayload(size int) []byte {
	b := make([]byte, size)
	rand.Read(b)
	return b
}

// ========== UDP METHODS ==========

// udp-basic: constant payload flood
func udpBasic(target string, port int, duration time.Duration, threads int, payloadSize int, stop *atomic.Bool) {
	addr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", target, port))
	if err != nil {
		fmt.Println("[!] Resolve error:", err)
		return
	}
	payload := bytes.Repeat([]byte("A"), payloadSize)

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialUDP("udp", nil, addr)
			if err != nil {
				return
			}
			defer conn.Close()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				n, _ := conn.Write(payload)
				atomic.AddUint64(&packetsSent, 1)
				atomic.AddUint64(&bytesSent, uint64(n))
			}
		}()
	}
	wg.Wait()
}

// udp-random: random sized / random content packets
func udpRandom(target string, port int, duration time.Duration, threads int, maxSize int, stop *atomic.Bool) {
	addr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", target, port))
	if err != nil {
		fmt.Println("[!] Resolve error:", err)
		return
	}

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialUDP("udp", nil, addr)
			if err != nil {
				return
			}
			defer conn.Close()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				size := 64 + int(atomic.AddUint64(&packetsSent, 0)%uint64(maxSize-64+1))
				payload := randomPayload(size)
				n, _ := conn.Write(payload)
				atomic.AddUint64(&packetsSent, 1)
				atomic.AddUint64(&bytesSent, uint64(n))
			}
		}()
	}
	wg.Wait()
}

// udp-burst: short high-rate bursts with pauses (stresses buffers differently)
func udpBurst(target string, port int, duration time.Duration, threads int, payloadSize int, stop *atomic.Bool) {
	addr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", target, port))
	if err != nil {
		fmt.Println("[!] Resolve error:", err)
		return
	}
	payload := bytes.Repeat([]byte("B"), payloadSize)

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialUDP("udp", nil, addr)
			if err != nil {
				return
			}
			defer conn.Close()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				// Burst of 200 packets
				for j := 0; j < 200 && time.Now().Before(end) && !stop.Load(); j++ {
					n, _ := conn.Write(payload)
					atomic.AddUint64(&packetsSent, 1)
					atomic.AddUint64(&bytesSent, uint64(n))
				}
				time.Sleep(5 * time.Millisecond) // short pause
			}
		}()
	}
	wg.Wait()
}

// ========== TCP METHODS ==========

// tcp-data: connect once per worker and stream data
func tcpData(target string, port int, duration time.Duration, threads int, payloadSize int, stop *atomic.Bool) {
	payload := bytes.Repeat([]byte("C"), payloadSize)
	addr := fmt.Sprintf("%s:%d", target, port)

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
				if err != nil {
					continue
				}
				conn.SetDeadline(end)
				for time.Now().Before(end) && !stop.Load() {
					n, err := conn.Write(payload)
					if err != nil {
						break
					}
					atomic.AddUint64(&packetsSent, 1)
					atomic.AddUint64(&bytesSent, uint64(n))
				}
				conn.Close()
			}
		}()
	}
	wg.Wait()
}

// tcp-connect: rapid connect / close (connection exhaustion style)
func tcpConnect(target string, port int, duration time.Duration, threads int, stop *atomic.Bool) {
	addr := fmt.Sprintf("%s:%d", target, port)

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				conn, err := net.DialTimeout("tcp", addr, 1*time.Second)
				if err == nil {
					atomic.AddUint64(&packetsSent, 1)
					conn.Close()
				}
			}
		}()
	}
	wg.Wait()
}

// tcp-slow: slowloris-style – open connections and drip data slowly
func tcpSlow(target string, port int, duration time.Duration, threads int, stop *atomic.Bool) {
	addr := fmt.Sprintf("%s:%d", target, port)
	header := []byte("GET / HTTP/1.1\r\nHost: localhost\r\n")

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
				if err != nil {
					continue
				}
				conn.Write(header)
				// Keep connection open, send a byte every few seconds
				for time.Now().Before(end) && !stop.Load() {
					_, err := conn.Write([]byte("X"))
					if err != nil {
						break
					}
					atomic.AddUint64(&packetsSent, 1)
					atomic.AddUint64(&bytesSent, 1)
					time.Sleep(2 * time.Second)
				}
				conn.Close()
			}
		}()
	}
	wg.Wait()
}

// ========== LAYER 7 HTTP METHODS ==========

func httpGet(target string, port int, duration time.Duration, threads int, path string, stop *atomic.Bool) {
	url := fmt.Sprintf("http://%s:%d%s", target, port, path)
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        threads * 2,
			MaxIdleConnsPerHost: threads * 2,
			DisableKeepAlives:   false,
		},
	}

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				req, err := http.NewRequest("GET", url, nil)
				if err != nil {
					continue
				}
				req.Header.Set("User-Agent", "LocalStresser/1.0")
				req.Header.Set("Accept", "*/*")
				resp, err := client.Do(req)
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					atomic.AddUint64(&packetsSent, 1)
					atomic.AddUint64(&bytesSent, uint64(resp.ContentLength))
				}
			}
		}()
	}
	wg.Wait()
}

func httpPost(target string, port int, duration time.Duration, threads int, path string, bodySize int, stop *atomic.Bool) {
	url := fmt.Sprintf("http://%s:%d%s", target, port, path)
	body := bytes.Repeat([]byte("P"), bodySize)
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        threads * 2,
			MaxIdleConnsPerHost: threads * 2,
			DisableKeepAlives:   false,
		},
	}

	var wg sync.WaitGroup
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(duration)
			for time.Now().Before(end) && !stop.Load() {
				req, err := http.NewRequest("POST", url, bytes.NewReader(body))
				if err != nil {
					continue
				}
				req.Header.Set("User-Agent", "LocalStresser/1.0")
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Content-Length", fmt.Sprintf("%d", bodySize))
				resp, err := client.Do(req)
				if err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					atomic.AddUint64(&packetsSent, 1)
					atomic.AddUint64(&bytesSent, uint64(bodySize))
				}
			}
		}()
	}
	wg.Wait()
}

func printStats(stop *atomic.Bool, done chan struct{}) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	var lastPackets, lastBytes uint64
	start := time.Now()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			p := atomic.LoadUint64(&packetsSent)
			b := atomic.LoadUint64(&bytesSent)
			elapsed := time.Since(start).Seconds()
			pps := float64(p - lastPackets)
			bps := float64(b - lastBytes)
			fmt.Printf("\r[*] Packets: %d (%.0f/s) | Bytes: %d (%.1f KB/s) | Elapsed: %.1fs",
				p, pps, b, bps/1024, elapsed)
			lastPackets, lastBytes = p, b
		}
	}
}

func main() {
	target := flag.String("target", "127.0.0.1", "Target IP (must be local to this machine)")
	port := flag.Int("port", 80, "Target port")
	method := flag.String("method", "", "Method: udp-basic, udp-random, udp-burst, tcp-data, tcp-connect, tcp-slow, http-get, http-post")
	threads := flag.Int("threads", 50, "Number of concurrent workers")
	duration := flag.Float64("duration", 30, "Duration in seconds")
	payloadSize := flag.Int("size", 1024, "Payload / body size in bytes")
	path := flag.String("path", "/", "HTTP path for Layer-7 methods")
	flag.Parse()

	if *method == "" {
		fmt.Println("Local-only multi-method stress tester (TCP / UDP / Layer-7)")
		fmt.Println("ONLY works against IP addresses belonging to this machine.")
		fmt.Println()
		fmt.Println("Usage:")
		fmt.Println("  ./local_stresser -target 127.0.0.1 -port 8080 -method udp-basic -threads 100 -duration 20")
		fmt.Println()
		fmt.Println("Available methods:")
		fmt.Println("  UDP:")
		fmt.Println("    udp-basic   - Constant payload UDP flood")
		fmt.Println("    udp-random  - Random size & content UDP packets")
		fmt.Println("    udp-burst   - High-rate bursts with short pauses")
		fmt.Println("  TCP:")
		fmt.Println("    tcp-data    - Connect and continuously stream data")
		fmt.Println("    tcp-connect - Rapid open/close connection flood")
		fmt.Println("    tcp-slow    - Slow drip (slowloris-style) connections")
		fmt.Println("  Layer-7 HTTP:")
		fmt.Println("    http-get    - Concurrent HTTP GET requests")
		fmt.Println("    http-post   - Concurrent HTTP POST requests with body")
		fmt.Println()
		fmt.Println("Flags: -target -port -method -threads -duration -size -path")
		os.Exit(1)
	}

	localIPs := getLocalIPs()
	fmt.Println("[*] Detected local IPs:")
	for ip := range localIPs {
		fmt.Println("   ", ip)
	}

	if !isLocalTarget(*target, localIPs) {
		fmt.Printf("[!] ERROR: Target %s is NOT a local IP of this machine.\n", *target)
		fmt.Println("    This tool is intentionally restricted to the host it runs on for legal/safety reasons.")
		os.Exit(1)
	}

	if *port < 1 || *port > 65535 {
		fmt.Println("[!] Invalid port")
		os.Exit(1)
	}

	dur := time.Duration(*duration * float64(time.Second))
	stop := &atomic.Bool{}
	done := make(chan struct{})

	fmt.Printf("[*] Starting method=%s target=%s:%d threads=%d duration=%.1fs size=%d\n",
		*method, *target, *port, *threads, *duration, *payloadSize)
	fmt.Println("[*] Press Ctrl+C to stop early")
	fmt.Println()

	go printStats(stop, done)

	start := time.Now()
	switch strings.ToLower(*method) {
	case "udp-basic":
		udpBasic(*target, *port, dur, *threads, *payloadSize, stop)
	case "udp-random":
		udpRandom(*target, *port, dur, *threads, *payloadSize, stop)
	case "udp-burst":
		udpBurst(*target, *port, dur, *threads, *payloadSize, stop)
	case "tcp-data":
		tcpData(*target, *port, dur, *threads, *payloadSize, stop)
	case "tcp-connect":
		tcpConnect(*target, *port, dur, *threads, stop)
	case "tcp-slow":
		tcpSlow(*target, *port, dur, *threads, stop)
	case "http-get":
		httpGet(*target, *port, dur, *threads, *path, stop)
	case "http-post":
		httpPost(*target, *port, dur, *threads, *path, *payloadSize, stop)
	default:
		fmt.Println("[!] Unknown method:", *method)
		os.Exit(1)
	}

	stop.Store(true)
	close(done)
	elapsed := time.Since(start)
	fmt.Printf("\n[*] Finished in %.2fs | Total packets: %d | Total bytes: %d\n",
		elapsed.Seconds(), atomic.LoadUint64(&packetsSent), atomic.LoadUint64(&bytesSent))
}
