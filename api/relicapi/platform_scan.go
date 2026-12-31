package relicapi

import (
	"context"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/access/auth"
	"relic/internal/artifacts/formats/docker"
	"relic/internal/artifacts/repository"
)

var worstScanFirst = []relicv1.ScanStatus{
	relicv1.ScanStatus_SCAN_STATUS_FAILED,
	relicv1.ScanStatus_SCAN_STATUS_UNAVAILABLE,
	relicv1.ScanStatus_SCAN_STATUS_QUEUED,
	relicv1.ScanStatus_SCAN_STATUS_SKIPPED,
	relicv1.ScanStatus_SCAN_STATUS_PARTIAL,
	relicv1.ScanStatus_SCAN_STATUS_DONE,
}

func platformScans(ctx context.Context, d Dependencies, repo, folder string) (*relicv1.ItemScan, error) {
	out := emptyScan()
	if d.ContainerImages == nil || folder == "" {
		return out, nil
	}

	image, err := d.ContainerImages.ImageInfo(ctx, repo, folder)
	if errors.Is(err, docker.ErrNotImage) || errors.Is(err, docker.ErrManifestInvalid) {
		return out, nil
	}

	if err != nil {
		return nil, err
	}

	out.Source = docker.ListFile

	var folders []string

	for _, p := range image.Platforms {
		hex, ok := docker.ParseDigest(p.Digest)
		child := path.Join(path.Dir(folder), docker.LayerName(hex))

		if !ok || p.IsAttestation() || slices.Contains(folders, child) {
			continue
		}

		folders = append(folders, child)
		out.Platforms = append(out.Platforms, &relicv1.PlatformScan{
			Platform: p.Name(),
			Path:     child,
			Status:   relicv1.ScanStatus_SCAN_STATUS_NONE,
			Reason:   "not stored",
		})
	}

	if len(folders) > 0 {
		manifests, err := d.ScanResults.ImageManifests(ctx, repo, folders)
		if err != nil {
			return nil, err
		}

		if err := addPlatformScans(ctx, d, repo, manifests, out); err != nil {
			return nil, err
		}
	}

	if out.GetStatus() == relicv1.ScanStatus_SCAN_STATUS_NONE {
		out.Status = relicv1.ScanStatus_SCAN_STATUS_SKIPPED
		out.Reason = "no platform image is stored"
	}

	return out, nil
}

func addPlatformScans(
	ctx context.Context,
	d Dependencies,
	repo string,
	manifests map[string]string,
	out *relicv1.ItemScan,
) error {
	merge := platformMerge{
		out:  out,
		seen: map[string]bool{},
	}

	for _, platform := range out.GetPlatforms() {
		sha256Hex, stored := manifests[platform.GetPath()]
		if !stored {
			continue
		}

		scanned := emptyScan()

		if can(ctx, d, repo, platform.GetPath(), auth.ActionRead) != nil {
			scanned.Status = relicv1.ScanStatus_SCAN_STATUS_SKIPPED
			scanned.Reason = "no read permission"
		} else {
			var err error

			scanned, err = fileScan(ctx, d, repository.Item{
				Repository: repo,
				Parent:     platform.GetPath(),
				Name:       imageManifest,
				Checksums: repository.Checksums{
					SHA256: sha256Hex,
				},
			}, imageManifest)
			if err != nil {
				return err
			}
		}

		platform.Status, platform.Reason = scanned.GetStatus(), scanned.GetReason()
		platform.Components, platform.Counts = scanned.GetComponents(), scanned.GetCounts()

		merge.add(platform.GetPlatform(), scanned)
	}

	sortFindings(out.GetFindings())

	return nil
}

type platformMerge struct {
	out  *relicv1.ItemScan
	seen map[string]bool
}

func (m platformMerge) isNew(parts ...string) bool {
	key := strings.Join(parts, "\x00")
	isSeen := m.seen[key]
	m.seen[key] = true

	return !isSeen
}

func (m platformMerge) add(platform string, scanned *relicv1.ItemScan) {
	out := m.out

	rank, worst := slices.Index(worstScanFirst, scanned.GetStatus()), slices.Index(worstScanFirst, out.GetStatus())
	if rank >= 0 && (worst < 0 || rank < worst) {
		out.Status, out.Reason = scanned.GetStatus(), ""
		if scanned.GetReason() != "" {
			out.Reason = platform + ": " + scanned.GetReason()
		}
	}

	out.Components += scanned.GetComponents()

	built, oldest := scanned.GetVulnerabilityDatabaseBuilt(), out.GetVulnerabilityDatabaseBuilt()
	if oldest == nil || built != nil && built.AsTime().Before(oldest.AsTime()) {
		out.VulnerabilityDatabaseBuilt = built
	}

	for _, f := range scanned.GetFindings() {
		if m.isNew("finding", f.GetId(), f.GetPurl()) {
			out.Findings = append(out.Findings, f)
			out.Counts[string(severityOf(f.GetSeverity()))]++
		}
	}

	for _, i := range scanned.GetIssues() {
		if m.isNew(
			"issue",
			i.GetAnalyzer(),
			i.GetRule(),
			i.GetFile(),
			strconv.Itoa(int(i.GetLine())),
			i.GetResource(),
		) {
			out.Issues = append(out.Issues, i)
		}
	}

	for _, r := range scanned.GetRisks() {
		if m.isNew("risk", r.GetKind(), r.GetPurl()) {
			out.Risks = append(out.Risks, r)
		}
	}
}
