package sftp

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/ilaziness/vela/internal/remotefs"
)

// validateRemotePaste resolves aliases before existing copy/move code can
// replace destinations. In particular, no target may contain another source.
func validateRemotePaste(client remotefs.Client, sources []string, destination string, preserveLinks bool) error {
	resolveEntry := func(name string) (string, error) {
		name = path.Clean(name)
		if preserveLinks {
			info, err := client.Lstat(name)
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				parent, err := resolveRemotePastePath(client, path.Dir(name))
				return path.Join(parent, path.Base(name)), err
			}
		}
		return resolveRemotePastePath(client, name)
	}
	destReal, err := resolveRemotePastePath(client, destination)
	if err != nil {
		return err
	}
	var realSources, targets []string
	seen := map[string]bool{}
	for _, source := range sources {
		real, err := resolveEntry(source)
		if err != nil {
			return err
		}
		if real == "/" {
			return errors.New("cannot paste filesystem root")
		}
		target := path.Join(destReal, path.Base(source))
		if seen[target] {
			return errors.New("duplicate paste destination")
		}
		seen[target] = true
		if _, err := client.Lstat(target); err == nil {
			target, err = resolveEntry(target)
			if err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		realSources, targets = append(realSources, real), append(targets, target)
	}
	within := func(base, candidate string) bool {
		return base == candidate || strings.HasPrefix(candidate, strings.TrimSuffix(base, "/")+"/")
	}
	for _, source := range realSources {
		for _, target := range targets {
			if within(source, target) || within(target, source) {
				return errors.New("paste destination overlaps a source")
			}
		}
	}
	return nil
}

// Some servers implement REALPATH by cleaning lexical components only, so
// follow each symbolic link explicitly rather than trusting REALPATH alone.
func resolveRemotePastePath(client remotefs.Client, source string) (string, error) {
	clean, err := client.RealPath(source)
	if err != nil {
		return "", err
	}
	for links := 0; links < 40; links++ {
		current, found := "/", false
		parts := strings.Split(strings.TrimPrefix(path.Clean(clean), "/"), "/")
		for i, part := range parts {
			if part == "" {
				continue
			}
			current = path.Join(current, part)
			info, err := client.Lstat(current)
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			target, err := client.ReadLink(current)
			if err != nil {
				return "", err
			}
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(current), target)
			}
			clean = path.Join(append([]string{target}, parts[i+1:]...)...)
			found = true
			break
		}
		if !found {
			return path.Clean(clean), nil
		}
	}
	return "", errors.New("too many symbolic links in paste path")
}
