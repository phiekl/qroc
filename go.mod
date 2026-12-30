module pxy.se/go/qroc

go 1.27.4

ignore (
	./android
	./deps
)

require (
	filippo.io/age v1.4.0
	github.com/landlock-lsm/go-landlock v0.11.2
	github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
	golang.org/x/crypto v0.62.0
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0
	pxy.se/go/croc-client v0.2.0
	pxy.se/go/ssh-sign v0.5.3
)

require (
	filippo.io/edwards25519 v1.2.0 // indirect
	filippo.io/hpke v0.4.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/schollz/pake/v3 v3.2.2 // indirect
	github.com/tscholl2/siec v0.0.0-20240310163802-c2c6f6198406 // indirect
	kernel.org/pub/linux/libs/security/libcap/psx v1.2.78 // indirect
)
