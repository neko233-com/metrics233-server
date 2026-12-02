package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/neko233-com/metrics233-server/internal/model"
)

type businessInstanceRename struct {
	Identity model.BusinessIdentity `json:"identity"`
	Name     string                 `json:"name"`
}

// ConfigureBusinessInstanceRenames installs exact-scope mappings before the store serves traffic.
func (s *Store) ConfigureBusinessInstanceRenames(ctx context.Context, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if len(raw) > 32<<10 {
		return errors.New("business instance rename configuration exceeds 32 KiB")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var entries []businessInstanceRename
	if err := decoder.Decode(&entries); err != nil || entries == nil || decoder.Decode(new(any)) != io.EOF || len(entries) > 32 {
		return errors.New("business instance renames require a JSON array of at most 32 entries")
	}
	targets := make(map[model.BusinessIdentity]string, len(entries))
	former := make(map[model.BusinessIdentity]string, len(entries))
	for _, entry := range entries {
		old, valid := businessIdentity(entry.Identity.Labels())
		if !valid || entry.Name == "" || entry.Name != strings.TrimSpace(entry.Name) ||
			entry.Name == old.Instance || !validDirectoryFilter(entry.Name, 128) {
			return errors.New("business instance rename needs a full identity and a distinct, valid instance name")
		}
		updated := old
		updated.Instance = entry.Name
		if targets[old] != "" || targets[updated] != "" || former[old] != "" || former[updated] != "" {
			return errors.New("business instance renames cannot overlap within an identity scope")
		}
		var exists bool
		if err := s.DB.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM business_instances WHERE id=?)",
			BusinessInstanceID(updated)).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errors.New("business instance rename target already has an independent catalog entry")
		}
		targets[old] = entry.Name
		former[updated] = old.Instance
	}
	s.businessInstanceNames, s.businessInstanceFormerNames = targets, former
	return nil
}

func (s *Store) normalizeBusinessInstanceNames(samples []model.Sample) []model.Sample {
	if len(s.businessInstanceNames) == 0 {
		return samples
	}
	updated := samples
	cloned := false
	for i, sample := range samples {
		if name := s.businessInstanceNames[businessIdentityFromLabels(sample.Labels)]; name != "" {
			if !cloned {
				updated = slices.Clone(samples)
				cloned = true
			}
			updated[i].Labels = maps.Clone(sample.Labels)
			updated[i].Labels["instance"] = name
		}
	}
	return updated
}

func (s *Store) businessInstanceCatalogIdentity(identity model.BusinessIdentity) model.BusinessIdentity {
	if former := s.businessInstanceFormerNames[identity]; former != "" {
		identity.Instance = former
	}
	return identity
}

// BusinessInstanceRecordID returns the stable directory record ID for an observed series.
func (s *Store) BusinessInstanceRecordID(labels map[string]string) string {
	return BusinessInstanceID(s.businessInstanceCatalogIdentity(businessIdentityFromLabels(labels)))
}

func (s *Store) businessInstanceNameSearch(query string) string {
	if query == "" || len(s.businessInstanceNames) == 0 {
		return "[]"
	}
	matches := []string{}
	query = strings.ToLower(query)
	for identity, name := range s.businessInstanceNames {
		if strings.Contains(strings.ToLower(name), query) {
			matches = append(matches, BusinessInstanceID(identity))
		}
	}
	data, _ := json.Marshal(matches)
	return string(data)
}
