package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
)

// Extract only flat, regular archive members. Even signed archives cannot cause
// path traversal, link extraction, unbounded expansion or duplicate executables.
// The executable is written to out before the archive is fully checked: on error
// the caller discards it.
func extractNightlyBinary(name string, archive io.Reader, out io.Writer) error {
	if strings.HasSuffix(name, ".zip") {
		// Only Windows archives are zip, and zip needs random access.
		raw, err := io.ReadAll(archive)
		if err != nil {
			return err
		}
		binary, err := extractNightlyZip(raw)
		if err != nil {
			return err
		}
		_, err = out.Write(binary)
		return err
	}
	if !strings.HasSuffix(name, ".tar.gz") {
		return errors.New("selfupdate: unsupported nightly archive")
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: maxBinaryBytes + (16 << 20)}
	reader := tar.NewReader(limited)
	seen := map[string]bool{}
	found := false
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if !releaseidentity.SafeName(header.Name) || seen[header.Name] || len(seen) >= 32 || (header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA) || header.Size < 0 || header.Size > maxBinaryBytes {
			return errors.New("selfupdate: unsafe nightly archive member")
		}
		seen[header.Name] = true
		if header.Name == "hikyo" {
			found = true
			count, err := io.Copy(out, io.LimitReader(reader, maxBinaryBytes+1))
			if err != nil || count != header.Size || count == 0 {
				return errors.New("selfupdate: unreadable nightly executable")
			}
		}
	}
	// Consume the bounded gzip tail too so its checksum is verified.
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N <= 0 {
		return errors.New("selfupdate: nightly archive exceeds expansion bound")
	}
	if !found {
		return errors.New("selfupdate: nightly archive has no executable")
	}
	return nil
}

func extractNightlyZip(raw []byte) ([]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	if len(reader.File) > 32 {
		return nil, errors.New("selfupdate: nightly archive member bound exceeded")
	}
	seen := map[string]bool{}
	var binary []byte
	var total uint64
	for _, file := range reader.File {
		if !releaseidentity.SafeName(file.Name) || seen[file.Name] || !file.Mode().IsRegular() || file.UncompressedSize64 > maxBinaryBytes {
			return nil, errors.New("selfupdate: unsafe nightly archive member")
		}
		seen[file.Name] = true
		total += file.UncompressedSize64
		if total > maxBinaryBytes+(16<<20) {
			return nil, errors.New("selfupdate: nightly archive exceeds expansion bound")
		}
		input, err := file.Open()
		if err != nil {
			return nil, err
		}
		if file.Name == "hikyo.exe" {
			binary, err = io.ReadAll(io.LimitReader(input, maxBinaryBytes+1))
			if err == nil && (len(binary) == 0 || uint64(len(binary)) != file.UncompressedSize64) {
				err = errors.New("selfupdate: unreadable nightly executable")
			}
		} else {
			var count int64
			count, err = io.Copy(io.Discard, io.LimitReader(input, maxBinaryBytes+1))
			if err == nil && uint64(count) != file.UncompressedSize64 {
				err = errors.New("selfupdate: unreadable nightly archive member")
			}
		}
		if err := errors.Join(err, input.Close()); err != nil {
			return nil, err
		}
	}
	if binary == nil {
		return nil, errors.New("selfupdate: nightly archive has no executable")
	}
	return binary, nil
}
