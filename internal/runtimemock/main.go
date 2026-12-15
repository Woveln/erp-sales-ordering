// 仅用于运行时隔离验收的本地 DNS/HTTPS 模拟器，不进入生产镜像和正式二进制。
// 默认在 127.0.0.1 提供最小 DNS 应答和带自签 CA 的 HTTPS /v1/session 服务。
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type certificateAuthorities struct {
	trustedCert *x509.Certificate
	trustedKey  *ecdsa.PrivateKey
	unknownCert *x509.Certificate
	unknownKey  *ecdsa.PrivateKey
	trustedPEM  []byte
}

func makeCA(commonName string) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return cert, key, pemData, nil
}

func makeLeaf(ca *x509.Certificate, caKey *ecdsa.PrivateKey, dnsNames []string, ips []net.IP) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "sales-runtime-check"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return tls.X509KeyPair(certPEM, keyPEM)
}

type dnsServer struct {
	logFile *os.File
	mu      sync.Mutex
}

func (server *dnsServer) logQuery(name string, qtype uint16) {
	server.mu.Lock()
	defer server.mu.Unlock()
	fmt.Fprintf(server.logFile, "%s %d\n", name, qtype)
	_ = server.logFile.Sync()
}

func parseQuestion(packet []byte) (string, uint16, int, error) {
	if len(packet) < 12 {
		return "", 0, 0, errors.New("short DNS header")
	}
	if binary.BigEndian.Uint16(packet[4:6]) != 1 {
		return "", 0, 0, errors.New("unexpected question count")
	}
	offset := 12
	var labels []string
	for {
		if offset >= len(packet) {
			return "", 0, 0, errors.New("truncated name")
		}
		length := int(packet[offset])
		offset++
		if length == 0 {
			break
		}
		if length&0xc0 != 0 || offset+length > len(packet) {
			return "", 0, 0, errors.New("invalid label")
		}
		labels = append(labels, strings.ToLower(string(packet[offset:offset+length])))
		offset += length
	}
	if offset+4 > len(packet) {
		return "", 0, 0, errors.New("truncated question")
	}
	qtype := binary.BigEndian.Uint16(packet[offset : offset+2])
	offset += 4
	name := strings.Join(labels, ".") + "."
	if len(labels) == 0 {
		name = "."
	}
	return name, qtype, offset, nil
}

func (server *dnsServer) respond(request []byte) []byte {
	name, qtype, questionEnd, err := parseQuestion(request)
	if err != nil {
		return nil
	}
	server.logQuery(name, qtype)
	if name == "timeout.test.local." {
		return nil
	}
	rcode := uint16(3)
	answerCount := uint16(0)
	known := name == "bridge.test.local." || name == "bridge."
	if known {
		rcode = 0
		if qtype == 1 {
			answerCount = 1
		}
	}
	flags := binary.BigEndian.Uint16(request[2:4])
	responseFlags := uint16(0x8000|0x0080|rcode) | (flags & 0x0100)
	response := make([]byte, 12, questionEnd+16)
	copy(response[:2], request[:2])
	binary.BigEndian.PutUint16(response[2:4], responseFlags)
	binary.BigEndian.PutUint16(response[4:6], 1)
	binary.BigEndian.PutUint16(response[6:8], answerCount)
	binary.BigEndian.PutUint16(response[8:10], 0)
	binary.BigEndian.PutUint16(response[10:12], 0)
	response = append(response, request[12:questionEnd]...)
	if answerCount == 1 {
		answer := []byte{0xc0, 0x0c, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c, 0x00, 0x04, 127, 0, 0, 1}
		response = append(response, answer...)
	}
	return response
}

func serveDNS(server *dnsServer, addr string) error {
	udpConn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, peer, err := udpConn.ReadFrom(buffer)
			if err != nil {
				return
			}
			if reply := server.respond(append([]byte(nil), buffer[:n]...)); reply != nil {
				_, _ = udpConn.WriteTo(reply, peer)
			}
		}
	}()
	tcpListener, err := net.Listen("tcp", addr)
	if err != nil {
		_ = udpConn.Close()
		return err
	}
	go func() {
		for {
			conn, err := tcpListener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var length [2]byte
				if _, err := io.ReadFull(conn, length[:]); err != nil {
					return
				}
				size := int(binary.BigEndian.Uint16(length[:]))
				if size > 4096 {
					return
				}
				request := make([]byte, size)
				if _, err := io.ReadFull(conn, request); err != nil {
					return
				}
				reply := server.respond(request)
				if reply == nil {
					return
				}
				response := make([]byte, 2+len(reply))
				binary.BigEndian.PutUint16(response[:2], uint16(len(reply)))
				copy(response[2:], reply)
				_, _ = conn.Write(response)
			}(conn)
		}
	}()
	return nil
}

func serveTLS(addr string, cert tls.Certificate, ready chan<- error) {
	listener, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		ready <- err
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/session", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"ok":true,"session":{"login_count":0}}`))
	})
	mux.HandleFunc("/healthz", func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("ok"))
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ready <- nil
	_ = server.Serve(listener)
}

func main() {
	dir := flag.String("dir", "", "输出 CA 的目录")
	readyFile := flag.String("ready", "", "就绪标记文件")
	dnsAddr := flag.String("dns-addr", "127.0.0.1:53", "DNS 监听地址")
	dnsLog := flag.String("dns-log", "", "DNS 查询日志文件")
	validAddr := flag.String("tls-valid", "", "受信 CA 的有效 HTTPS 地址")
	wrongAddr := flag.String("tls-wrong", "", "受信 CA 但主机名不匹配的 HTTPS 地址")
	unknownAddr := flag.String("tls-unknown", "", "未知 CA 的 HTTPS 地址")
	flag.Parse()
	if *dir == "" || *readyFile == "" || *dnsLog == "" {
		log.Fatal("缺少 -dir、-ready 或 -dns-log")
	}
	if err := os.MkdirAll(*dir, 0755); err != nil {
		log.Fatal(err)
	}
	logOutput, err := os.OpenFile(*dnsLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		log.Fatal(err)
	}
	defer logOutput.Close()

	trustedCert, trustedKey, trustedPEM, err := makeCA("sales-runtime-check-trusted-ca")
	if err != nil {
		log.Fatal(err)
	}
	unknownCert, unknownKey, _, err := makeCA("sales-runtime-check-unknown-ca")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*dir, "ca.pem"), trustedPEM, 0644); err != nil {
		log.Fatal(err)
	}
	validCert, err := makeLeaf(trustedCert, trustedKey,
		[]string{"bridge.test.local", "bridge", "hostbridge", "localhost"},
		[]net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")})
	if err != nil {
		log.Fatal(err)
	}
	wrongCert, err := makeLeaf(trustedCert, trustedKey, []string{"wrong.test.local"}, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		log.Fatal(err)
	}
	unknownLeaf, err := makeLeaf(unknownCert, unknownKey, []string{"bridge.test.local"}, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		log.Fatal(err)
	}
	server := &dnsServer{logFile: logOutput}
	if err := serveDNS(server, *dnsAddr); err != nil {
		log.Fatal(err)
	}
	ready := make(chan error, 3)
	count := 0
	for _, item := range []struct {
		addr string
		cert tls.Certificate
	}{{*validAddr, validCert}, {*wrongAddr, wrongCert}, {*unknownAddr, unknownLeaf}} {
		if item.addr == "" {
			continue
		}
		count++
		go serveTLS(item.addr, item.cert, ready)
	}
	for range count {
		if err := <-ready; err != nil {
			log.Fatal(err)
		}
	}
	if err := os.WriteFile(*readyFile, []byte("ready\n"), 0644); err != nil {
		log.Fatal(err)
	}
	select {}
}
