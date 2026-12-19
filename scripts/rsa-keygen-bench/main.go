// rsa-keygen-bench measures how long RSA key generation and signing take on
// the machine it runs on. See README.md for when and how to use it.
package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const signRuns = 10

func main() {
	bitsFlag := flag.String("bits", "2048,3072", "comma-separated key sizes to measure")
	runs := flag.Int("runs", 10, "keys to generate per size")

	flag.Parse()

	if err := run(*bitsFlag, *runs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(bitsList string, runs int) error {
	if runs < 1 {
		return fmt.Errorf("-runs must be at least 1")
	}

	var sizes []int

	for _, s := range strings.Split(bitsList, ",") {
		bits, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return fmt.Errorf("invalid key size %q", s)
		}

		sizes = append(sizes, bits)
	}

	fmt.Printf("%s/%s, %d CPU(s), %s\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), runtime.Version())

	for _, bits := range sizes {
		if err := measure(bits, runs); err != nil {
			return fmt.Errorf("RSA-%d: %w", bits, err)
		}
	}

	return nil
}

func measure(bits, runs int) error {
	fmt.Printf("\nRSA-%d\n", bits)

	var (
		key   *rsa.PrivateKey
		times []time.Duration
		total time.Duration
	)

	for i := range runs {
		start := time.Now()

		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			return err
		}

		d := time.Since(start)
		key, times, total = k, append(times, d), total+d

		// Printed as it goes: a single key can take very long on a speaker.
		fmt.Printf("  key %2d: %s\n", i+1, d.Round(time.Millisecond))
	}

	slices.Sort(times)

	fmt.Printf("  generate: min %s, median %s, mean %s, max %s\n",
		times[0].Round(time.Millisecond),
		times[len(times)/2].Round(time.Millisecond),
		(total / time.Duration(runs)).Round(time.Millisecond),
		times[len(times)-1].Round(time.Millisecond))

	digest := sha256.Sum256([]byte("rsa-keygen-bench"))
	start := time.Now()

	for range signRuns {
		if _, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:]); err != nil {
			return err
		}
	}

	fmt.Printf("  sign (once per TLS handshake): %s\n", (time.Since(start) / signRuns).Round(10*time.Microsecond))

	return nil
}
