# RSA key generation benchmark

Measures how long RSA key generation and signing take on a speaker or another
slow machine. Use it before changing the key size in
`pkg/service/certmanager`: the service generates its CA key before it starts
answering requests on a fresh install, and RSA-4096 once blocked that for
minutes on slow ARM hardware.

It only uses the CPU and writes no files. The speaker may respond slowly while
it runs.

## On a speaker

```bash
make build-rsa-keygen-bench

# -O because speakers have no sftp-server, +ssh-rsa for their host key.
scp -O -oHostKeyAlgorithms=+ssh-rsa build/rsa-keygen-bench-linux-armv7 root@<speaker-ip>:/tmp/rsa-keygen-bench
ssh -oHostKeyAlgorithms=+ssh-rsa root@<speaker-ip> "/tmp/rsa-keygen-bench; rm /tmp/rsa-keygen-bench"
```

For a Raspberry Pi with a 64-bit OS, use `build/rsa-keygen-bench-linux-arm64`.
On the local machine: `go run ./scripts/rsa-keygen-bench`.

## Options

- `-bits 2048,3072`: key sizes to measure
- `-runs 10`: keys to generate per size

## Reading the result

Finding primes is a matter of luck, so single runs vary a lot. Compare the
median and look at the maximum. A fresh install generates two keys: the CA key,
which delays the HTTP server, and the server key, which is generated in the
background and only delays HTTPS. After that, a new server key is needed about
once a year.

Results from a SoundTouch 20, and why the service uses 2048 bits, are in the
[HTTPS guide](../../docs/content/docs/guides/HTTPS-SETUP.md#key-size).
