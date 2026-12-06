package localfs

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CompressZip creates a ZIP without altering sources or replacing an existing
// archive. Unsafe/special entries are rejected instead of silently skipped.
func CompressZip(ctx context.Context, paths []string, output string) error {
	if len(paths) == 0 {
		return errors.New("no files selected")
	}
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(output)
		}
	}()
	archive := zip.NewWriter(file)
	for _, source := range paths {
		absolute, err := filepath.Abs(source)
		if err != nil {
			_ = archive.Close()
			_ = file.Close()
			return err
		}
		if sameCopyPath(absolute, output) {
			_ = archive.Close()
			_ = file.Close()
			return errors.New("archive equals source")
		}
		err = filepath.WalkDir(source, func(full string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if sameCopyPath(full, output) {
				return errors.New("archive destination is inside a selected directory")
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.IsDir() && !info.Mode().IsRegular() {
				return fmt.Errorf("unsupported archive member %q", full)
			}
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(filepath.Dir(source), full)
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(relative)
			if info.IsDir() {
				header.Name += "/"
			} else {
				header.Method = zip.Deflate
			}
			writer, err := archive.CreateHeader(header)
			if err != nil || info.IsDir() {
				return err
			}
			input, err := os.Open(full)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(writer, &contextReader{ctx: ctx, reader: input})
			return errors.Join(copyErr, input.Close())
		})
		if err != nil {
			_ = archive.Close()
			_ = file.Close()
			return err
		}
	}
	err = errors.Join(archive.Close(), file.Close())
	ok = err == nil
	return err
}

func sameCopyPath(a, b string) bool {
	aa, _ := filepath.Abs(a)
	bb, _ := filepath.Abs(b)
	return copyPathKey(aa) == copyPathKey(bb)
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

// ExtractArchive writes into a private staging tree, then installs one new
// sibling folder. No archive member can traverse out or follow a symlink.
func ExtractArchive(ctx context.Context, source string) error {
	name := filepath.Base(source)
	lower := strings.ToLower(name)
	var suffix string
	for _, ext := range []string{".tar.gz", ".tgz", ".zip", ".tar"} {
		if strings.HasSuffix(lower, ext) {
			suffix = ext
			break
		}
	}
	if suffix == "" {
		return errors.New("supported archives: ZIP, TAR, TAR.GZ")
	}
	target := filepath.Join(filepath.Dir(source), name[:len(name)-len(suffix)])
	if target == source {
		return errors.New("invalid extraction folder")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", target, os.ErrExist)
	}
	stage, err := os.MkdirTemp(filepath.Dir(source), ".vela-extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	write := func(name string, mode os.FileMode, reader io.Reader) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if !filepath.IsLocal(clean) || strings.ContainsAny(name, "\\:\x00") {
			return fmt.Errorf("unsafe archive member %q", name)
		}
		if clean == "." && mode.IsDir() {
			return nil
		}
		if !mode.IsDir() && !mode.IsRegular() {
			return fmt.Errorf("unsupported archive member %q", name)
		}
		full := filepath.Join(stage, clean)
		if mode.IsDir() {
			return os.MkdirAll(full, 0755)
		}
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			return err
		}
		file, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, &contextReader{ctx: ctx, reader: reader})
		return errors.Join(copyErr, file.Close())
	}
	if suffix == ".zip" {
		reader, err := zip.OpenReader(source)
		if err != nil {
			return err
		}
		defer reader.Close()
		for _, member := range reader.File {
			input, err := member.Open()
			if err != nil {
				return err
			}
			err = errors.Join(write(member.Name, member.Mode(), input), input.Close())
			if err != nil {
				return err
			}
		}
	} else {
		file, err := os.Open(source)
		if err != nil {
			return err
		}
		defer file.Close()
		var input io.Reader = file
		if suffix != ".tar" {
			gz, err := gzip.NewReader(file)
			if err != nil {
				return err
			}
			defer gz.Close()
			input = gz
		}
		reader := tar.NewReader(input)
		for {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if err := write(header.Name, header.FileInfo().Mode(), reader); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(stage, target)
}
