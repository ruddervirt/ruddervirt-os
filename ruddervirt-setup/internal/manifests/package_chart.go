// SPDX-License-Identifier: GPL-3.0-only

package manifests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/base64"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"time"
)

// chartsFS embeds the local charts (ruddervirt-setup/internal/manifests/charts/).
// These charts hold small ruddervirt objects that no upstream chart has. They
// are not published. PackageChart puts one into the spec.chartContent field
// of a k3s HelmChart. The "all:" prefix keeps files that start with "_" or
// ".", for example templates/_helpers.tpl.
//
//go:embed all:charts
var chartsFS embed.FS

// chartArchiveTime is the modification time of each file in the archive.
// A fixed time makes the archive bytes the same on each run.
var chartArchiveTime = time.Unix(0, 0).UTC()

// PackageChart makes a .tgz chart archive from the embedded charts/<name>
// directory and returns it as base64, for the spec.chartContent field of a
// k3s HelmChart. The output depends only on the embedded files: the entries
// are sorted, and the time, mode, and owner of each entry are fixed. Thus a
// second apply of the same HelmChart changes nothing, and helm-controller
// does not start an upgrade.
func PackageChart(name string) (string, error) {
	root := "charts/" + name
	if _, err := fs.Stat(chartsFS, root+"/Chart.yaml"); err != nil {
		return "", fmt.Errorf("unknown chart %q: %w", name, err)
	}

	var files []string
	if err := fs.WalkDir(chartsFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	}); err != nil {
		return "", err
	}
	sort.Strings(files)

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return "", err
	}
	gz.ModTime = chartArchiveTime
	tw := tar.NewWriter(gz)
	for _, p := range files {
		data, err := chartsFS.ReadFile(p)
		if err != nil {
			return "", err
		}
		// Helm expects each entry under a top directory with the chart name,
		// for example "ruddervirt-storage/Chart.yaml".
		rel := path.Join(name, p[len(root)+1:])
		hdr := &tar.Header{
			Name:     rel,
			Mode:     0o644,
			Size:     int64(len(data)),
			ModTime:  chartArchiveTime,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return "", err
		}
		if _, err := tw.Write(data); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
