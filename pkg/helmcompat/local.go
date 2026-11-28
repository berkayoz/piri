package helmcompat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
)

// IsLocalChart reports whether path is a chart directory (with Chart.yaml
// and no piri.yaml) or a chart archive (.tgz that isn't a .piri.tgz).
func IsLocalChart(path string) bool {
	if strings.HasSuffix(path, ".piri.tgz") {
		return false
	}
	if strings.HasSuffix(path, ".tgz") || strings.HasSuffix(path, ".tar.gz") {
		st, err := os.Stat(path)
		return err == nil && st.Mode().IsRegular()
	}
	if _, err := os.Stat(filepath.Join(path, "piri.yaml")); err == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(path, "Chart.yaml"))
	return err == nil
}

// LoadPath loads a local chart directory or archive. A directory is
// packaged the way `helm package` does (honoring .helmignore); its Digest
// is empty, since a directory has no archive to pin.
func LoadPath(path string) (*Chart, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().IsRegular() {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return Load(data)
	}
	ch, err := loader.LoadDir(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	tmp, err := os.MkdirTemp("", "piri-chart-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	file, err := chartutil.Save(ch, tmp)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	c, err := Load(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Digest = ""
	return c, nil
}
