package registry

import (
	"context"
	"fmt"

	"piri.dev/piri/pkg/archive"
	"piri.dev/piri/pkg/pkgsrc"
)

// Files fetches a package's archive and returns its file tree. The
// archive's piri.yaml must agree with the config's name and version, so a
// manifest can't point a verified name at other code.
func (s *Store) Files(ctx context.Context, p *Package) (*pkgsrc.Package, []byte, error) {
	data, err := s.Layer(ctx, p, ContentMediaType)
	if err != nil {
		return nil, nil, err
	}
	src, err := archive.Load(data, p.Ref.String())
	if err != nil {
		return nil, nil, err
	}
	if m := src.Manifest.Metadata; m.Name != p.Manifest.Metadata.Name || m.Version != p.Manifest.Metadata.Version {
		return nil, nil, fmt.Errorf("%s: the archive contains %s@%s but the package config says %s@%s",
			p.Ref, m.Name, m.Version, p.Manifest.Metadata.Name, p.Manifest.Metadata.Version)
	}
	return src, data, nil
}
