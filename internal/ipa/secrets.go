package ipa

import (
	"archive/zip"
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
)

// secretPatterns are high-signal secret formats matched against raw entry
// bytes. They are deliberately narrow to keep noise low on dev binaries.
var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"private key", regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY(?: BLOCK)?-----`)},
	{"AWS access key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"Google API key", regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35}`)},
	{"GitHub token", regexp.MustCompile(`gh[pousr]_[0-9A-Za-z]{20,}`)},
	{"Stripe live key", regexp.MustCompile(`sk_live_[0-9A-Za-z]{20,}`)},
	{"Slack token", regexp.MustCompile(`xox[baprs]-[0-9A-Za-z\-]{10,}`)},
	{"Twilio API key", regexp.MustCompile(`SK[0-9a-fA-F]{32}`)},
	{"SendGrid key", regexp.MustCompile(`SG\.[0-9A-Za-z\-_]{20,}`)},
}

// ScanSecrets inspects every entry of the IPA for high-signal secret
// patterns (private keys, cloud API keys, tokens) and returns one
// human-readable finding per (entry, pattern), e.g.
// "Payload/App.app/embedded.mobileprovision: private key".
//
// It is a push-time warning, not a hard gate: dev binaries legitimately
// contain dev credentials. Memory stays bounded by scanning 1 MiB chunks
// with a tail overlap so patterns crossing chunk boundaries still match.
func ScanSecrets(ipaPath string) ([]string, error) {
	f, err := os.Open(ipaPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	zr, err := zip.NewReader(f, fi.Size())
	if err != nil {
		return nil, fmt.Errorf("ipa %s: not a valid zip archive: %w", ipaPath, err)
	}

	const (
		chunkSize = 1 << 20 // 1 MiB
		overlap   = 4096
	)
	var findings []string
	var total uint64
	for _, entry := range zr.File {
		if len(findings) >= 1000 {
			break
		}
		if entry.UncompressedSize64 > maxEntrySize {
			continue // oversized entries are skipped: real secrets live in small files
		}
		if total+entry.UncompressedSize64 > maxTotalRead {
			break
		}
		total += entry.UncompressedSize64
		rc, err := entry.Open()
		if err != nil {
			continue
		}
		matched := map[string]bool{}
		var tail []byte
		reader := bufio.NewReaderSize(rc, 64*1024)
		for {
			chunk := make([]byte, chunkSize)
			n, readErr := io.ReadFull(reader, chunk)
			chunk = chunk[:n]
			scan := make([]byte, 0, len(tail)+len(chunk))
			scan = append(scan, tail...)
			scan = append(scan, chunk...)
			for _, p := range secretPatterns {
				if matched[p.name] {
					continue
				}
				if loc := p.re.FindIndex(scan); loc != nil {
					matched[p.name] = true
					findings = append(findings, fmt.Sprintf("%s: %s (%.48s…)",
						entry.Name, p.name, scan[loc[0]:loc[1]]))
				}
			}
			if len(chunk) > overlap {
				tail = append(tail[:0], chunk[len(chunk)-overlap:]...)
			} else {
				tail = append(tail[:0], chunk...)
			}
			if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
				break
			}
			if readErr != nil {
				break
			}
		}
		rc.Close()
	}
	sort.Strings(findings)
	return findings, nil
}
