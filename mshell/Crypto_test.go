package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"runtime"
	"testing"
)

// TestCipherNewCoversCipher checks that every member of the built-in
// Cipher enum has an AEAD and a key size, and that no others do.
func TestCipherNewCoversCipher(t *testing.T) {
	d := builtinEnums(t)["Cipher"]
	if d == nil {
		t.Fatal("Cipher is not a built-in enum")
	}
	var news, sizes []string
	for k := range cipherNew {
		news = append(news, k)
	}
	for k := range cipherKeySizes {
		sizes = append(sizes, k)
	}
	sameNames(t, "cipherNew", d.Members, news)
	sameNames(t, "cipherKeySizes", d.Members, sizes)
}

// TestEncryptRoundTrip checks that each cipher decrypts what it encrypts,
// refuses a changed tag, and rejects parts of the wrong length.
func TestEncryptRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	plaintext := []byte("attack at dawn")
	for member := range cipherNew {
		aead, err := aeadFor(member, key)
		if err != nil {
			t.Fatalf("%s: %v", member, err)
		}
		e, err := encryptRandomNonce(aead, plaintext)
		if err != nil {
			t.Fatalf("%s: %v", member, err)
		}
		if len(e.nonce) != aead.NonceSize() || len(e.ciphertext) != len(plaintext) || len(e.tag) != 16 {
			t.Errorf("%s: lengths %d %d %d", member, len(e.nonce), len(e.ciphertext), len(e.tag))
		}
		got, ok, err := decryptParts(member, aead, e)
		if err != nil || !ok || string(got) != string(plaintext) {
			t.Errorf("%s: decrypt gave %q, %v, %v", member, got, ok, err)
		}
		changed := e
		changed.tag = append(e.tag[:15:15], e.tag[15]^1)
		if _, ok, err := decryptParts(member, aead, changed); ok || err != nil {
			t.Errorf("%s: a changed tag gave %v, %v", member, ok, err)
		}
		short := e
		short.nonce = e.nonce[:4]
		if _, _, err := decryptParts(member, aead, short); err == nil {
			t.Errorf("%s: a short nonce was not an error", member)
		}
		short = e
		short.tag = e.tag[:4]
		if _, _, err := decryptParts(member, aead, short); err == nil {
			t.Errorf("%s: a short tag was not an error", member)
		}
	}
}

// TestCompressionFormatsCoverCompression checks that every member of the
// built-in Compression enum has a format, and that no others do.
func TestCompressionFormatsCoverCompression(t *testing.T) {
	d := builtinEnums(t)["Compression"]
	if d == nil {
		t.Fatal("Compression is not a built-in enum")
	}
	var formats []string
	for k := range compressionFormats {
		formats = append(formats, k)
	}
	sameNames(t, "compressionFormats", d.Members, formats)
}

// TestCompressRoundTrip checks that each format decompresses what it
// compresses, for sizes from empty to larger than the 32 KiB the formats
// look back over, and that compressing the same data twice, the second
// time with a writer used before, gives the same bytes.
func TestCompressRoundTrip(t *testing.T) {
	for member, f := range compressionFormats {
		for _, n := range []int{0, 1, 100, 70000, 1 << 20} {
			data := make([]byte, n)
			for i := range data {
				data[i] = byte(i * i >> 8)
			}
			packed := f.compress(data)
			if again := f.compress(data); !bytes.Equal(packed, again) {
				t.Errorf("%s: compressing %d bytes twice gave different results", member, n)
			}
			got, err := f.decompress(packed, 0)
			if err != nil || !bytes.Equal(got, data) {
				t.Errorf("%s: %d bytes did not round trip: %v", member, n, err)
			}
		}
	}
}

// TestDecompressOtherTools checks data compressed by Python's zlib and
// gzip modules at level 9, which Go's writers never produce.
func TestDecompressOtherTools(t *testing.T) {
	want := "hello hello hello hello\n"
	for member, packed := range map[string]string{
		"compressionZlib":    "78dacb48cdc9c957c84027b90070be08bb",
		"compressionGzip":    "1f8b0800000000000203cb48cdc9c957c84027b9000088590b18000000",
		"compressionDeflate": "cb48cdc9c957c84027b900",
	} {
		data, err := hex.DecodeString(packed)
		if err != nil {
			t.Fatal(err)
		}
		got, err := compressionFormats[member].decompress(data, 0)
		if err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", member, got, err)
		}
	}
}

// TestDecompressRejectsBadData checks that data cut short at any length,
// data with bytes after its end, and data with one bit changed are all
// errors that name the format, and that only gzip joins two streams.
func TestDecompressRejectsBadData(t *testing.T) {
	data := []byte("hello hello hello hello\n")
	for member, f := range compressionFormats {
		packed := f.compress(data)
		for n := 0; n < len(packed); n++ {
			if got, err := f.decompress(packed[:n], 0); err == nil {
				t.Errorf("%s: the first %d of %d bytes gave %q", member, n, len(packed), got)
			} else if want := "the " + f.name + " data stops before its end"; err.Error() != want {
				t.Errorf("%s: the first %d of %d bytes gave %q, want %q", member, n, len(packed), err, want)
			}
		}
		for extra, want := range map[string]string{
			"\x00":     "1 byte follows the end of the " + f.name + " data",
			"abc":      "3 bytes follow the end of the " + f.name + " data",
			"\x1f":     "1 byte follows the end of the " + f.name + " data",
			"\x1f\x00": "2 bytes follow the end of the " + f.name + " data",
		} {
			_, err := f.decompress(append(bytes.Clone(packed), extra...), 0)
			if err == nil || err.Error() != want {
				t.Errorf("%s: %q after the data gave %v, want %q", member, extra, err, want)
			}
		}
		twice, err := f.decompress(append(bytes.Clone(packed), packed...), 0)
		if f.concatenated {
			if err != nil || string(twice) != string(data)+string(data) {
				t.Errorf("%s: two streams gave %q, %v", member, twice, err)
			}
			// A second stream that is cut short is not bytes after the end.
			if _, err := f.decompress(append(bytes.Clone(packed), packed[:5]...), 0); err == nil || err.Error() != "the gzip data stops before its end" {
				t.Errorf("%s: a second stream cut short gave %v", member, err)
			}
		} else if want := fmt.Sprintf("%d bytes follow the end of the %s data", len(packed), f.name); err == nil || err.Error() != want {
			t.Errorf("%s: two streams gave %v, want %q", member, err, want)
		}
	}
	for _, member := range []string{"compressionZlib", "compressionGzip"} {
		f := compressionFormats[member]
		packed := f.compress(data)
		packed[0] ^= 1
		if _, err := f.decompress(packed, 0); err == nil || err.Error() != "the data does not start with a "+f.name+" header" {
			t.Errorf("%s: a changed first byte gave %v", member, err)
		}
		packed[0] ^= 1
		// The checksum is the last 4 bytes of zlib data, and the 4 bytes
		// before the length at the end of gzip data.
		at := len(packed) - 1
		if member == "compressionGzip" {
			at = len(packed) - 5
		}
		packed[at] ^= 1
		if _, err := f.decompress(packed, 0); err == nil || err.Error() != "the "+f.name+" checksum does not match the decompressed data" {
			t.Errorf("%s: a changed checksum gave %v", member, err)
		}
	}
	// 0x07 starts a block of type 3, which deflate does not define.
	if _, err := compressionFormats["compressionDeflate"].decompress([]byte{0x07}, 0); err == nil || err.Error() != "the deflate data is corrupt" {
		t.Errorf("a block of an undefined type gave %v", err)
	}
	// Bit 5 of the second byte asks for a preset dictionary.
	if _, err := compressionFormats["compressionZlib"].decompress([]byte{0x78, 0xbb, 0, 0, 0, 2}, 0); err == nil || err.Error() != "the zlib data needs a preset dictionary, which decompress cannot take" {
		t.Errorf("zlib data with a preset dictionary gave %v", err)
	}
}

// TestDecompressGzipLength checks gzip data large enough that decompress
// makes room from the length in its last 4 bytes: the result has little
// spare room, streams joined in either order decompress whether the last
// length is smaller or larger than the whole, and a wrong length is an
// error.
func TestDecompressGzipLength(t *testing.T) {
	f := compressionFormats["compressionGzip"]
	large := make([]byte, 1<<20)
	for i := range large {
		large[i] = byte(i * i >> 8)
	}
	small := []byte("hello hello hello hello\n")
	packedLarge, packedSmall := f.compress(large), f.compress(small)

	got, err := f.decompress(packedLarge, 0)
	if err != nil || !bytes.Equal(got, large) {
		t.Fatalf("%d bytes did not round trip: %v", len(large), err)
	}
	if spare := cap(got) - len(got); spare > len(got)/8 {
		t.Errorf("%d bytes came back with room for %d more", len(got), spare)
	}

	for _, order := range [][2][]byte{{large, small}, {small, large}} {
		joined := append(f.compress(order[0]), f.compress(order[1])...)
		got, err := f.decompress(joined, 0)
		if want := append(bytes.Clone(order[0]), order[1]...); err != nil || !bytes.Equal(got, want) {
			t.Errorf("streams of %d and %d bytes: got %d bytes, %v", len(order[0]), len(order[1]), len(got), err)
		}
	}

	// The length is the last 4 bytes, lowest byte first.
	for _, packed := range [][]byte{packedLarge, packedSmall} {
		for _, at := range []int{len(packed) - 1, len(packed) - 4} {
			wrong := bytes.Clone(packed)
			wrong[at] ^= 0x40
			if _, err := f.decompress(wrong, 0); err == nil || err.Error() != "the gzip checksum does not match the decompressed data" {
				t.Errorf("a changed length in %d bytes gave %v", len(packed), err)
			}
		}
	}
}

// TestDecompressLimit checks that decompress gives data of exactly the
// limit, gives an err for one byte more, counts gzip streams written one
// after another together, and treats a limit of 0 as none.
func TestDecompressLimit(t *testing.T) {
	data := make([]byte, 100000)
	for i := range data {
		data[i] = byte(i * i >> 8)
	}
	n := int64(len(data))
	for member, f := range compressionFormats {
		packed := f.compress(data)
		for _, limit := range []int64{0, n, n + 1, math.MaxInt64} {
			if got, err := f.decompress(packed, limit); err != nil || !bytes.Equal(got, data) {
				t.Errorf("%s: %d bytes with a limit of %d: got %d bytes, %v", member, n, limit, len(got), err)
			}
		}
		for _, limit := range []int64{1, 511, 512, n - 1} {
			want := fmt.Sprintf("the %s data decompresses to more than the MSH_READ_LIMIT of %d bytes", f.name, limit)
			if got, err := f.decompress(packed, limit); err == nil || err.Error() != want {
				t.Errorf("%s: %d bytes with a limit of %d: got %d bytes, %v", member, n, limit, len(got), err)
			}
		}
		// Bad data within the limit is still reported as bad data.
		if _, err := f.decompress(packed[:len(packed)-1], n); err == nil || err.Error() != "the "+f.name+" data stops before its end" {
			t.Errorf("%s: data cut short with a limit gave %v", member, err)
		}
		if !f.concatenated {
			continue
		}
		twice := append(bytes.Clone(packed), packed...)
		if got, err := f.decompress(twice, 2*n); err != nil || len(got) != 2*len(data) {
			t.Errorf("%s: two streams with a limit of %d: got %d bytes, %v", member, 2*n, len(got), err)
		}
		// The first stream alone fills the limit, and the second is empty.
		if got, err := f.decompress(append(bytes.Clone(packed), f.compress(nil)...), n); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: a full stream then an empty one: got %d bytes, %v", member, len(got), err)
		}
		for _, limit := range []int64{n, 2*n - 1} {
			if _, err := f.decompress(twice, limit); err == nil || err.Error() != fmt.Sprintf("the gzip data decompresses to more than the MSH_READ_LIMIT of %d bytes", limit) {
				t.Errorf("%s: two streams with a limit of %d gave %v", member, limit, err)
			}
		}
	}
}

// TestDecompressStatedLengthIsBounded checks that the length gzip data
// states, which nothing has checked, makes room for no more than the
// limit and than decompressRoomMax: for a length that is a lie, and for
// a file cut short, whose last 4 bytes are not a length at all.
func TestDecompressStatedLengthIsBounded(t *testing.T) {
	f := compressionFormats["compressionGzip"]
	allocated := func(data []byte, limit int64) (uint64, error) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := f.decompress(data, limit)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc, err
	}
	// A gzip header, then a zero byte, which starts a block that is
	// corrupt, and a stated length of 4 GiB less 1.
	lie := make([]byte, 5<<20)
	copy(lie, []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff})
	copy(lie[len(lie)-4:], []byte{0xff, 0xff, 0xff, 0xff})
	// 1 MiB of slack covers a new reader and what other tests leave running.
	const slack = 1 << 20
	for _, c := range []struct {
		limit int64
		most  uint64
	}{{1 << 20, 1<<20 + slack}, {0, decompressRoomMax + slack}} {
		got, err := allocated(lie, c.limit)
		if err == nil || err.Error() != "the gzip data is corrupt" {
			t.Errorf("a stated length that is a lie, limit %d: %v", c.limit, err)
		}
		if got > c.most {
			t.Errorf("a stated length that is a lie, limit %d: allocated %d bytes, want at most %d", c.limit, got, c.most)
		}
	}

	// Bytes that do not compress, so the file cut short ends in bytes
	// that are far from the length of what came before them.
	data := make([]byte, 6<<20)
	state := uint32(1)
	for i := range data {
		state = state*1664525 + 1013904223
		data[i] = byte(state >> 24)
	}
	cut := f.compress(data)
	cut = cut[:len(cut)/2]
	limit := int64(8 << 20)
	got, err := allocated(cut, limit)
	if err == nil || err.Error() != "the gzip data stops before its end" {
		t.Errorf("a file cut short: %v", err)
	}
	// The room made at the start, and no growth past it.
	if most := uint64(limit) + slack; got > most {
		t.Errorf("a file cut short: allocated %d bytes, want at most %d", got, most)
	}
}

// TestCompressSizeBound checks how much longer than its input compress
// can make data that does not compress: 5 bytes for each 16384 and for
// the part left over, 5 for the empty block that ends the data, and the
// 18 bytes of the longest header and checksum, which are gzip's.
func TestCompressSizeBound(t *testing.T) {
	for member, f := range compressionFormats {
		for _, n := range []int{0, 1, 16383, 16384, 16385, 65535, 65536, 1 << 20} {
			data := make([]byte, n)
			state := uint32(n)
			for i := range data {
				state = state*1664525 + 1013904223
				data[i] = byte(state >> 24)
			}
			packed := f.compress(data)
			if len(packed) == 0 {
				t.Errorf("%s: %d bytes compressed to nothing", member, n)
			}
			if most := n + 5*(n/16384+2) + 18; len(packed) > most {
				t.Errorf("%s: %d bytes compressed to %d, want at most %d", member, n, len(packed), most)
			}
		}
	}
}

// BenchmarkCompressSmall measures compressing a small binary, as a loop
// over many of them does.
func BenchmarkCompressSmall(b *testing.B) {
	data := bytes.Repeat([]byte("hello "), 50)
	f := compressionFormats["compressionZlib"]
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		f.compress(data)
	}
}

// BenchmarkDecompressSmall measures decompressing a small binary.
func BenchmarkDecompressSmall(b *testing.B) {
	f := compressionFormats["compressionZlib"]
	packed := f.compress(bytes.Repeat([]byte("hello "), 50))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		f.decompress(packed, 0)
	}
}

// BenchmarkDecompressLarge measures decompressing a megabyte in each
// format. Only gzip data says how long its output is.
func BenchmarkDecompressLarge(b *testing.B) {
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i * i >> 8)
	}
	for _, member := range []string{"compressionZlib", "compressionGzip", "compressionDeflate"} {
		f := compressionFormats[member]
		packed := f.compress(data)
		b.Run(f.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for i := 0; i < b.N; i++ {
				f.decompress(packed, 0)
			}
		})
	}
}

// TestConcatBinaryGrowsOnlyNewest checks that '+' writes into a buffer's
// spare space only for the newest binary in it, so no binary changes.
func TestConcatBinaryGrowsOnlyNewest(t *testing.T) {
	a := concatBinary(newBinary([]byte{1}), newBinary([]byte{2}))
	b := concatBinary(a, newBinary([]byte{3}))
	if cap(a.Data) <= len(a.Data) || &b.Data[0] != &a.Data[0] {
		t.Fatal("joining onto the newest binary copied it")
	}
	c := concatBinary(a, newBinary([]byte{4}))
	if &c.Data[0] == &a.Data[0] {
		t.Fatal("joining onto an older binary did not copy it")
	}
	if string(b.Data) != "\x01\x02\x03" || string(c.Data) != "\x01\x02\x04" || string(a.Data) != "\x01\x02" {
		t.Errorf("got a=%x b=%x c=%x", a.Data, b.Data, c.Data)
	}
	// A slice shares the bytes but not the record, so it copies.
	s := newBinary(b.Data[:1])
	d := concatBinary(s, newBinary([]byte{5}))
	if &d.Data[0] == &b.Data[0] || string(b.Data) != "\x01\x02\x03" {
		t.Error("joining onto a slice wrote into its buffer")
	}
}

// TestAeadForCacheMatchesKeyAndCipher checks that aeadFor reuses an AEAD
// only for the same cipher and key bytes, even when the caller's key
// changes after the AEAD was made.
func TestAeadForCacheMatchesKeyAndCipher(t *testing.T) {
	key := make([]byte, 32)
	plaintext := []byte("attack at dawn")
	aead, err := aeadFor("cipherAesGcm", key)
	if err != nil {
		t.Fatal(err)
	}
	e, err := encryptRandomNonce(aead, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := aeadFor("cipherAesGcm", make([]byte, 32)); again != aead {
		t.Error("the same cipher and key did not reuse the AEAD")
	}
	key[0] = 1
	other, err := aeadFor("cipherAesGcm", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := decryptParts("cipherAesGcm", other, e); ok {
		t.Error("a changed key decrypted with the old key's AEAD")
	}
	if c, _ := aeadFor("cipherChaCha20Poly1305", key); c == other {
		t.Error("a different cipher reused the AEAD")
	}
	if _, err := aeadFor("cipherAesGcm", key[:5]); err == nil {
		t.Error("a 5 byte key was not an error")
	}
}

// TestBitwiseBinaryMatchesBytes checks and, or and xor against each byte
// for lengths that do and do not fill whole words.
func TestBitwiseBinaryMatchesBytes(t *testing.T) {
	for n := 0; n < 70; n++ {
		a, b := make([]byte, n), make([]byte, n)
		for i := range a {
			a[i], b[i] = byte(i*37+11), byte(i*101+3)
		}
		for _, op := range []string{"and", "or", "xor"} {
			got, err := bitwiseBinary(op, a, b)
			if err != nil {
				t.Fatal(err)
			}
			for i := range a {
				if want := byte(bitwiseInt(op, int(a[i]), int(b[i]))); got[i] != want {
					t.Fatalf("%s length %d byte %d: got %x, want %x", op, n, i, got[i], want)
				}
			}
		}
	}
}
