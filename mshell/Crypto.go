package main

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/chacha20poly1305"
)

// Byte, encryption and compression builtins: the bitwise words on int and
// binary, crc32, cryptoRandom, encrypt/decrypt with a Cipher, and
// compress/decompress with a Compression.

// bitwiseInt applies and, or or xor to two ints.
func bitwiseInt(op string, a, b int) int {
	switch op {
	case "and":
		return a & b
	case "or":
		return a | b
	default:
		return a ^ b
	}
}

// bitwiseBinary applies and, or or xor to each byte of a and b, which must
// have the same length.
func bitwiseBinary(op string, a, b []byte) ([]byte, error) {
	if len(a) != len(b) {
		return nil, checkedErrorf("'%s' needs two binaries of the same length, got lengths %d and %d.\n", op, len(a), len(b))
	}
	out := make([]byte, len(a))
	// The switch is outside the loops so op is compared once, not per byte.
	switch op {
	case "and":
		for i := range a {
			out[i] = a[i] & b[i]
		}
	case "or":
		for i := range a {
			out[i] = a[i] | b[i]
		}
	default:
		subtle.XORBytes(out, a, b)
	}
	return out, nil
}

// cipherNew makes the AEAD for each member of the built-in Cipher enum
// from a key. TestCipherNewCoversCipher keeps it in step with
// builtinDeclSource.
var cipherNew = map[string]func(key []byte) (cipher.AEAD, error){
	"cipherAesGcm":            newAesGcm,
	"cipherChaCha20Poly1305":  chacha20poly1305.New,
	"cipherXChaCha20Poly1305": chacha20poly1305.NewX,
}

// cipherKeySizes names the key lengths each Cipher member takes, for errors.
var cipherKeySizes = map[string]string{
	"cipherAesGcm":            "16, 24 or 32",
	"cipherChaCha20Poly1305":  "32",
	"cipherXChaCha20Poly1305": "32",
}

func newAesGcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// aeadCacheEntry is the last AEAD aeadFor made, with the cipher and a
// copy of the key it was made from.
type aeadCacheEntry struct {
	member string
	key    []byte
	aead   cipher.AEAD
}

// lastAead lets a loop that encrypts or decrypts many items with one key
// set the key up once. Pipeline stages run at the same time, so it is
// atomic; two stages using it at once at worst make the AEAD again.
var lastAead atomic.Pointer[aeadCacheEntry]

// aeadFor gives the AEAD that member names, using key.
func aeadFor(member string, key []byte) (cipher.AEAD, error) {
	if e := lastAead.Load(); e != nil && e.member == member && bytes.Equal(e.key, key) {
		return e.aead, nil
	}
	aead, err := newAeadFor(member, key)
	if err != nil {
		return nil, err
	}
	lastAead.Store(&aeadCacheEntry{member, bytes.Clone(key), aead})
	return aead, nil
}

// newAeadFor makes the AEAD that member names, using key.
func newAeadFor(member string, key []byte) (cipher.AEAD, error) {
	newAead, ok := cipherNew[member]
	if !ok {
		return nil, fmt.Errorf("unknown cipher %s", member)
	}
	aead, err := newAead(key)
	if err != nil {
		return nil, checkedErrorf("%s takes a key of %s bytes, got %d.\n", member, cipherKeySizes[member], len(key))
	}
	return aead, nil
}

// encrypted is what encrypt gives and decrypt takes: the Encrypted type.
type encrypted struct {
	nonce, ciphertext, tag []byte
}

// encryptRandomNonce encrypts plaintext with a new random nonce.
func encryptRandomNonce(aead cipher.AEAD, plaintext []byte) (encrypted, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return encrypted{}, err
	}
	sealed := aead.Seal(nil, nonce, plaintext, nil)
	split := len(sealed) - aead.Overhead()
	return encrypted{nonce, sealed[:split], sealed[split:]}, nil
}

// decryptParts reverses encryptRandomNonce. A nonce or tag of the wrong
// length is an error; a wrong key or changed data gives false.
func decryptParts(member string, aead cipher.AEAD, e encrypted) ([]byte, bool, error) {
	if len(e.nonce) != aead.NonceSize() {
		return nil, false, checkedErrorf("%s takes a nonce of %d bytes, got %d.\n", member, aead.NonceSize(), len(e.nonce))
	}
	if len(e.tag) != aead.Overhead() {
		return nil, false, checkedErrorf("%s takes a tag of %d bytes, got %d.\n", member, aead.Overhead(), len(e.tag))
	}
	// Open decrypts into the buffer it reads, so the plaintext needs no
	// second buffer.
	buf := make([]byte, 0, len(e.ciphertext)+len(e.tag))
	buf = append(append(buf, e.ciphertext...), e.tag...)
	plaintext, err := aead.Open(buf[:0], e.nonce, buf, nil)
	if err != nil {
		return nil, false, nil
	}
	return plaintext, true, nil
}

// popBinary pops a binary for word, naming it what in errors.
func (state *EvalState) popBinary(t *Token, stack *MShellStack, word string, what string) ([]byte, *EvalResult) {
	obj, err := stack.Pop()
	if err != nil {
		return nil, state.mismatchPtr(fmt.Sprintf("%d:%d: '%s' needs a binary %s, but the stack is empty.\n", t.Line, t.Column, word, what))
	}
	b, ok := obj.(MShellBinary)
	if !ok {
		return nil, state.mismatchPtr(fmt.Sprintf("%d:%d: '%s' expected a binary %s, found a %s (%s).\n", t.Line, t.Column, word, what, obj.TypeName(), obj.DebugString()))
	}
	return b.Data, nil
}

// popEnumMember pops a value of the built-in enum named enumName for
// word, and gives its member's name.
func (state *EvalState) popEnumMember(t *Token, stack *MShellStack, word string, enumName string) (string, *EvalResult) {
	obj, err := stack.Pop()
	if err != nil {
		return "", state.mismatchPtr(fmt.Sprintf("%d:%d: '%s' needs a %s, but the stack is empty.\n", t.Line, t.Column, word, enumName))
	}
	e, ok := obj.(*MShellEnum)
	if !ok || e.EnumName != enumName {
		return "", state.mismatchPtr(fmt.Sprintf("%d:%d: '%s' expected a %s on top of the stack, found a %s (%s).\n", t.Line, t.Column, word, enumName, obj.TypeName(), obj.DebugString()))
	}
	return e.Member, nil
}

// evalBitwise runs and, or or xor on two ints or two binaries, and xor on
// two bools. and/or on bools are handled by their own case.
func (state *EvalState) evalBitwise(t *Token, stack *MShellStack, obj1 MShellObject, obj2 MShellObject) *EvalResult {
	switch a := obj2.(type) {
	case MShellInt:
		if b, ok := obj1.(MShellInt); ok {
			stack.Push(MShellInt{bitwiseInt(t.Lexeme, a.Value, b.Value)})
			return nil
		}
	case MShellBinary:
		if b, ok := obj1.(MShellBinary); ok {
			out, err := bitwiseBinary(t.Lexeme, a.Data, b.Data)
			if err != nil {
				return state.failErrPtr(err, fmt.Sprintf("%d:%d: %s", t.Line, t.Column, err.Error()))
			}
			stack.Push(newBinary(out))
			return nil
		}
	case MShellBool:
		if b, ok := obj1.(MShellBool); ok && t.Lexeme == "xor" {
			stack.Push(MShellBool{a.Value != b.Value})
			return nil
		}
	}
	return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot apply '%s' to a %s and %s.\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj1.TypeName()))
}

// evalShift runs shl and shr: an int shifted left or right by a number of
// bits. shr copies the sign bit into the bits it opens up, so a negative
// int stays negative. Bits shifted past either end are dropped, and Go
// defines shifts of 64 or more, so only a negative count needs a check.
func (state *EvalState) evalShift(t *Token, stack *MShellStack) *EvalResult {
	obj1, obj2, err := stack.Pop2(*t)
	if err != nil {
		return state.mismatchPtr(err.Error())
	}
	count, ok := obj1.(MShellInt)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: The number of bits in '%s' is expected to be an integer, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj1.TypeName(), obj1.DebugString()))
	}
	value, ok := obj2.(MShellInt)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: The value to shift in '%s' is expected to be an integer, found a %s (%s)\n", t.Line, t.Column, t.Lexeme, obj2.TypeName(), obj2.DebugString()))
	}
	if count.Value < 0 {
		return state.checkedPtr(fmt.Sprintf("%d:%d: Cannot shift by %d bits in '%s', the number of bits cannot be negative.\n", t.Line, t.Column, count.Value, t.Lexeme))
	}
	if t.Lexeme == "shl" {
		stack.Push(MShellInt{value.Value << count.Value})
	} else {
		stack.Push(MShellInt{value.Value >> count.Value})
	}
	return nil
}

// evalToBinary runs toBinary: a list of ints, each 0 to 255, to binary.
func (state *EvalState) evalToBinary(t *Token, stack *MShellStack) *EvalResult {
	obj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do 'toBinary' operation on an empty stack.\n", t.Line, t.Column))
	}
	list, ok := obj.(*MShellList)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: 'toBinary' expected a list of int, found a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
	}
	out := make([]byte, len(list.Items))
	for i, item := range list.Items {
		n, ok := item.(MShellInt)
		if !ok {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: 'toBinary' expected a list of int, item %d is a %s (%s).\n", t.Line, t.Column, i, item.TypeName(), item.DebugString()))
		}
		if n.Value < 0 || n.Value > 255 {
			return state.checkedPtr(fmt.Sprintf("%d:%d: 'toBinary' takes ints from 0 to 255, item %d is %d.\n", t.Line, t.Column, i, n.Value))
		}
		out[i] = byte(n.Value)
	}
	stack.Push(newBinary(out))
	return nil
}

// evalByteList runs byteList: each byte of a binary as an int.
func (state *EvalState) evalByteList(t *Token, stack *MShellStack) *EvalResult {
	b, r := state.popBinary(t, stack, "byteList", "value")
	if r != nil {
		return r
	}
	list := NewList(len(b))
	for i, c := range b {
		list.Items[i] = MShellInt{int(c)}
	}
	stack.Push(list)
	return nil
}

// evalCrc32 runs crc32: the CRC-32 checksum of a binary as an int from 0
// to 4294967295. It is the checksum PNG chunks, zip entries and gzip files
// hold (the IEEE polynomial).
func (state *EvalState) evalCrc32(t *Token, stack *MShellStack) *EvalResult {
	b, r := state.popBinary(t, stack, "crc32", "value")
	if r != nil {
		return r
	}
	stack.Push(MShellInt{int(crc32.ChecksumIEEE(b))})
	return nil
}

// evalCryptoRandom runs cryptoRandom: n bytes from crypto/rand.
func (state *EvalState) evalCryptoRandom(t *Token, stack *MShellStack) *EvalResult {
	obj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: Cannot do 'cryptoRandom' operation on an empty stack.\n", t.Line, t.Column))
	}
	n, ok := obj.(MShellInt)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: 'cryptoRandom' expected an int, found a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
	}
	if n.Value < 0 {
		return state.checkedPtr(fmt.Sprintf("%d:%d: 'cryptoRandom' needs a count of 0 or more, got %d.\n", t.Line, t.Column, n.Value))
	}
	out := make([]byte, n.Value)
	if _, err := rand.Read(out); err != nil {
		return state.checkedPtr(fmt.Sprintf("%d:%d: 'cryptoRandom' could not read random bytes: %s\n", t.Line, t.Column, err.Error()))
	}
	stack.Push(newBinary(out))
	return nil
}

// evalEncrypt runs encrypt: (binary:data binary:key Cipher -- Encrypted).
func (state *EvalState) evalEncrypt(t *Token, stack *MShellStack) *EvalResult {
	member, r := state.popEnumMember(t, stack, "encrypt", "Cipher")
	if r != nil {
		return r
	}
	key, r := state.popBinary(t, stack, "encrypt", "key")
	if r != nil {
		return r
	}
	data, r := state.popBinary(t, stack, "encrypt", "input")
	if r != nil {
		return r
	}
	aead, err := aeadFor(member, key)
	if err != nil {
		return state.failErrPtr(err, fmt.Sprintf("%d:%d: 'encrypt': %s", t.Line, t.Column, err.Error()))
	}
	e, err := encryptRandomNonce(aead, data)
	if err != nil {
		return state.checkedPtr(fmt.Sprintf("%d:%d: 'encrypt' could not read a random nonce: %s\n", t.Line, t.Column, err.Error()))
	}
	dict := NewDict()
	dict.Items["nonce"] = newBinary(e.nonce)
	dict.Items["ciphertext"] = newBinary(e.ciphertext)
	dict.Items["tag"] = newBinary(e.tag)
	stack.Push(dict)
	return nil
}

// evalDecrypt runs decrypt:
// (Encrypted binary:key Cipher -- Maybe[binary]).
func (state *EvalState) evalDecrypt(t *Token, stack *MShellStack) *EvalResult {
	member, r := state.popEnumMember(t, stack, "decrypt", "Cipher")
	if r != nil {
		return r
	}
	key, r := state.popBinary(t, stack, "decrypt", "key")
	if r != nil {
		return r
	}
	obj, err := stack.Pop()
	if err != nil {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: 'decrypt' needs an Encrypted dictionary, but the stack is empty.\n", t.Line, t.Column))
	}
	dict, ok := obj.(*MShellDict)
	if !ok {
		return state.mismatchPtr(fmt.Sprintf("%d:%d: 'decrypt' expected an Encrypted dictionary, found a %s (%s).\n", t.Line, t.Column, obj.TypeName(), obj.DebugString()))
	}
	var parts [3][]byte
	for i, field := range []string{"nonce", "ciphertext", "tag"} {
		b, ok := dict.Items[field].(MShellBinary)
		if !ok {
			return state.mismatchPtr(fmt.Sprintf("%d:%d: 'decrypt' expected a binary '%s' field in its Encrypted dictionary.\n", t.Line, t.Column, field))
		}
		parts[i] = b.Data
	}
	aead, err := aeadFor(member, key)
	if err != nil {
		return state.failErrPtr(err, fmt.Sprintf("%d:%d: 'decrypt': %s", t.Line, t.Column, err.Error()))
	}
	plaintext, ok, err := decryptParts(member, aead, encrypted{parts[0], parts[1], parts[2]})
	if err != nil {
		return state.failErrPtr(err, fmt.Sprintf("%d:%d: 'decrypt': %s", t.Line, t.Column, err.Error()))
	}
	if ok {
		stack.Push(&Maybe{obj: newBinary(plaintext)})
	} else {
		stack.Push(&Maybe{obj: nil})
	}
	return nil
}

// compressionWriter is the part of the flate, zlib and gzip writers that
// compress uses.
type compressionWriter interface {
	io.WriteCloser
	Reset(w io.Writer)
}

// compressionFormat is how compress and decompress handle one member of
// the built-in Compression enum.
type compressionFormat struct {
	// name is what an error message calls the format.
	name string
	// writers holds writers that finished a compress, for the next one to
	// use. A new writer allocates over a megabyte before it compresses
	// anything, which a loop over many small binaries would pay each time.
	writers sync.Pool
	// readers holds readers that finished a decompress, for the next one
	// to use. A new reader allocates about 40 KiB.
	readers sync.Pool
	// open reads the format's header from r and gives a reader for the
	// data of one stream: old set to read r, or a new reader when old is
	// nil. When it fails it still gives old. The reader takes bytes from
	// r one at a time, so when the stream ends r is at the first byte
	// after it.
	open func(old io.ReadCloser, r *bytes.Reader) (io.ReadCloser, error)
	// concatenated is true when streams written one after another
	// decompress as one, which only gzip defines.
	concatenated bool
}

// compressionFormats has the format of each member of the built-in
// Compression enum. TestCompressionFormatsCoverCompression keeps it in
// step with builtinDeclSource.
var compressionFormats = map[string]*compressionFormat{
	"compressionZlib": {
		name:    "zlib",
		writers: sync.Pool{New: func() any { return zlib.NewWriter(nil) }},
		open: func(old io.ReadCloser, r *bytes.Reader) (io.ReadCloser, error) {
			if old == nil {
				return zlib.NewReader(r)
			}
			return old, old.(zlib.Resetter).Reset(r, nil)
		},
	},
	"compressionGzip": {
		name:    "gzip",
		writers: sync.Pool{New: func() any { return gzip.NewWriter(nil) }},
		open: func(old io.ReadCloser, r *bytes.Reader) (io.ReadCloser, error) {
			gz, _ := old.(*gzip.Reader)
			if gz == nil {
				gz = new(gzip.Reader)
			}
			err := gz.Reset(r)
			// Stop at the end of this stream; decompress starts the
			// next one, so it can tell another stream from other bytes.
			gz.Multistream(false)
			return gz, err
		},
		concatenated: true,
	},
	"compressionDeflate": {
		name: "deflate",
		writers: sync.Pool{New: func() any {
			// The only error is for a level that does not exist.
			w, _ := flate.NewWriter(nil, flate.DefaultCompression)
			return w
		}},
		open: func(old io.ReadCloser, r *bytes.Reader) (io.ReadCloser, error) {
			if old == nil {
				return flate.NewReader(r), nil
			}
			return old, old.(flate.Resetter).Reset(r, nil)
		},
	},
}

// compressionFormatOf gives the format of a member of the built-in
// Compression enum.
func compressionFormatOf(member string) *compressionFormat {
	f := compressionFormats[member]
	if f == nil {
		panic("compressionFormats has no format for the Compression member " + member)
	}
	return f
}

// deflateMaxRatio is the most bytes one byte of deflate data can
// decompress to: 2 bits can stand for a copy of 258 bytes.
const deflateMaxRatio = 1032

// decompressRoomMax is the most room decompress makes for its output from
// the length that gzip data states, which it does before it decompresses
// anything. The stated length is checked only at the end, and a file that
// is cut short or made to mislead can state any length. Past this size
// the buffer grows as the output arrives.
const decompressRoomMax = 256 << 20

// compress gives data in the format, at the default compression level.
func (f *compressionFormat) compress(data []byte) []byte {
	var out bytes.Buffer
	w := f.writers.Get().(compressionWriter)
	w.Reset(&out)
	// Write and Close fail only when the buffer they write to does, and a
	// bytes.Buffer never does.
	if _, err := w.Write(data); err != nil {
		panic("compress: writing " + f.name + " data to memory failed: " + err.Error())
	}
	if err := w.Close(); err != nil {
		panic("compress: finishing " + f.name + " data in memory failed: " + err.Error())
	}
	f.writers.Put(w)
	return out.Bytes()
}

// decompress reverses compress, giving at most limit bytes, or any number
// when limit is 0. The error says why data is not one whole stream of the
// format, or that it decompresses to more than limit bytes.
func (f *compressionFormat) decompress(data []byte, limit int64) ([]byte, error) {
	if limit < 0 {
		panic(fmt.Sprintf("decompress: the limit is %d, which is less than 0", limit))
	}
	src := bytes.NewReader(data)
	var out bytes.Buffer
	r, _ := f.readers.Get().(io.ReadCloser)
	defer func() {
		if r != nil {
			f.readers.Put(r)
		}
	}()
	// The last 4 bytes of gzip data hold the length of what its last
	// stream decompresses to. Nothing has checked that length yet, so
	// the room made for it is no more than the data could decompress to,
	// than decompressRoomMax, and than the limit.
	var room int64
	if f.concatenated && len(data) >= 4 {
		stated := int64(binary.LittleEndian.Uint32(data[len(data)-4:]))
		room = min(stated, int64(len(data))*deflateMaxRatio, decompressRoomMax)
		if limit > 0 {
			room = min(room, limit)
		}
	}
	// limited stops reading a stream one byte past the limit, which shows
	// the data is too long without decompressing the rest of it.
	var limited io.LimitedReader
	left := src.Len()
	for {
		var err error
		r, err = f.open(r, src)
		if err == nil {
			// Make room for all the output at once, now that the header
			// shows the data is gzip. Growing as the output arrives
			// instead copies it several times and leaves a buffer up to
			// twice its length. ReadFrom needs MinRead spare bytes to
			// find the end without growing again, and starts with that
			// many, which is enough for a small output.
			if room > bytes.MinRead {
				out.Grow(int(room) + bytes.MinRead)
				room = 0
			}
			var from io.Reader = r
			if limit > 0 {
				limited.R = r
				limited.N = min(limit-int64(out.Len()), math.MaxInt64-1) + 1
				from = &limited
			}
			_, err = out.ReadFrom(from)
			if err == nil && limit > 0 && int64(out.Len()) > limit {
				return nil, fmt.Errorf("the %s data decompresses to more than the %s of %d bytes", f.name, readLimitEnvVar, limit)
			}
		}
		if err == nil {
			err = r.Close()
		}
		if err != nil {
			return nil, f.describeError(err)
		}
		// Each stream takes some of the data, so the loop ends.
		before := left
		left = src.Len()
		if left >= before {
			panic(fmt.Sprintf("decompress: a %s stream ended with %d bytes left, and it started with %d", f.name, left, before))
		}
		if left == 0 {
			if int64(out.Len()) > int64(len(data))*deflateMaxRatio {
				panic(fmt.Sprintf("decompress: %d bytes of %s data gave %d bytes, more than deflate can", len(data), f.name, out.Len()))
			}
			return out.Bytes(), nil
		}
		// What follows a gzip stream must be another one, so bytes that
		// do not hold a gzip header are reported as following the data.
		if !f.concatenated || left < 2 || data[len(data)-left] != 0x1f || data[len(data)-left+1] != 0x8b {
			return nil, f.trailingError(left)
		}
	}
}

// trailingError is for count bytes that follow the end of the compressed
// data and are not more of it.
func (f *compressionFormat) trailingError(count int) error {
	if count == 1 {
		return fmt.Errorf("1 byte follows the end of the %s data", f.name)
	}
	return fmt.Errorf("%d bytes follow the end of the %s data", count, f.name)
}

// describeError says what err, from one of the Go readers, found wrong.
func (f *compressionFormat) describeError(err error) error {
	var corrupt flate.CorruptInputError
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("the %s data stops before its end", f.name)
	case errors.Is(err, zlib.ErrHeader), errors.Is(err, gzip.ErrHeader):
		return fmt.Errorf("the data does not start with a %s header", f.name)
	case errors.Is(err, zlib.ErrChecksum), errors.Is(err, gzip.ErrChecksum):
		return fmt.Errorf("the %s checksum does not match the decompressed data", f.name)
	case errors.Is(err, zlib.ErrDictionary):
		return fmt.Errorf("the %s data needs a preset dictionary, which decompress cannot take", f.name)
	case errors.As(err, &corrupt):
		return fmt.Errorf("the %s data is corrupt", f.name)
	}
	return err
}

// evalCompress runs compress: (binary Compression -- binary).
func (state *EvalState) evalCompress(t *Token, stack *MShellStack) *EvalResult {
	member, r := state.popEnumMember(t, stack, "compress", "Compression")
	if r != nil {
		return r
	}
	data, r := state.popBinary(t, stack, "compress", "input")
	if r != nil {
		return r
	}
	stack.Push(newBinary(compressionFormatOf(member).compress(data)))
	return nil
}

// evalDecompress runs decompress:
// (binary Compression -- Result[binary str]). MSH_READ_LIMIT is the most
// bytes it gives.
func (state *EvalState) evalDecompress(t *Token, stack *MShellStack) *EvalResult {
	member, r := state.popEnumMember(t, stack, "decompress", "Compression")
	if r != nil {
		return r
	}
	data, r := state.popBinary(t, stack, "decompress", "input")
	if r != nil {
		return r
	}
	// Read at each call, so setenv in a script changes it.
	limit, err := readLimit()
	if err != nil {
		return state.checkedPtr(fmt.Sprintf("%d:%d: Cannot decompress: %s\n", t.Line, t.Column, err.Error()))
	}
	out, err := compressionFormatOf(member).decompress(data, limit)
	if err != nil {
		stack.Push(newResult(false, MShellString{Content: err.Error()}))
	} else {
		stack.Push(newResult(true, newBinary(out)))
	}
	return nil
}
