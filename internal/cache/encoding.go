package cache

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"github.com/Takishima/nix-ready/internal/untrusted"
)

const (
	// What Nix asks for from 2.34 on, where its curl decodes the answer.
	acceptedEncodings = "deflate, gzip, br, zstd"
	// As in curl 8.23.0 (MAX_ENCODE_STACK in lib/content_encoding.c).
	maxEncodings = 5
	// The limit of libzstd, which curl leaves as it is.
	maxZstdWindow = 1 << 27
)

// decode undoes what the Content-Encoding headers name, the last name first, as curl does.
func decode(content []byte, headers []string) ([]byte, error) {
	var names []string
	for name := range strings.SplitSeq(strings.Join(headers, ","), ",") {
		if name = strings.ToLower(strings.Trim(name, " \t")); name != "" {
			names = append(names, name)
		}
	}
	if len(names) > maxEncodings {
		return nil, fmt.Errorf("the answer has %d encodings, and at most %d are decoded", len(names), maxEncodings)
	}
	for _, name := range slices.Backward(names) {
		// curl decodes nothing where nothing came, whatever the encoding is called.
		if len(content) == 0 {
			break
		}
		decoded, err := decodeOne(name, content)
		if err != nil {
			return nil, fmt.Errorf("cannot undo the Content-Encoding %s: %w", untrusted.Quote(name), err)
		}
		content = decoded
	}
	return content, nil
}

func decodeOne(name string, content []byte) ([]byte, error) {
	if name == "zstd" {
		return decodeZstd(content)
	}
	source := bytes.NewReader(content)
	decoder, spare, err := decoderFor(name, source)
	if err != nil {
		return nil, err
	}
	decoded, err := readWhole(decoder)
	// Nix refuses these bytes when the answer has an ETag, and reads the file when it has none.
	if err == nil && source.Len() > spare {
		err = errors.New("bytes follow its end")
	}
	return decoded, err
}

// decoderFor also says how many bytes may follow the end of the stream.
func decoderFor(name string, source *bytes.Reader) (io.Reader, int, error) {
	switch name {
	case "identity", "none":
		return source, 0, nil
	case "gzip", "x-gzip":
		decoder, err := gzip.NewReader(source)
		if err != nil {
			return nil, 0, err
		}
		// curl stops after the first member.
		decoder.Multistream(false)
		return decoder, 0, nil
	case "deflate":
		// Like curl, it reads a stream without the zlib header too, and lets four bytes follow it.
		if decoder, err := zlib.NewReader(source); err == nil {
			return decoder, 0, nil
		}
		source.Seek(0, io.SeekStart)
		return flate.NewReader(source), 4, nil
	case "br":
		return brotli.NewReader(source), 0, nil
	}
	return nil, 0, fmt.Errorf("only %s are decoded", acceptedEncodings)
}

// decodeZstd decodes in one call. Read as a stream, a frame takes the memory of the window
// that it asks for, whatever it holds.
func decodeZstd(content []byte) ([]byte, error) {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	decoded, err := decoder.DecodeAll(content, make([]byte, 0, maxFileSize))
	if errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		err = errTooLarge
	}
	return decoded, err
}
