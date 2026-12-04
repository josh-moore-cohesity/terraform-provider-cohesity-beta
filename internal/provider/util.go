package provider

import (
	"context"
	"fmt"
	"strings"

	"terraform-provider-cohesity/internal/client"
)

// deepMerge recursively merges src into dst: maps merge key by key, anything
// else (including lists) in src replaces dst. Used to overlay Terraform-managed
// fields onto an object fetched from the cluster so unmanaged fields survive a PUT.
func deepMerge(dst, src map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				dst[k] = deepMerge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
	return dst
}

func inList(s string, list ...string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// updateSourceCredentials edits a registered source's credentials the way the
// community updateAWSCredentials.py does: GET the source's hierarchy, change the
// credentials inside entityInfo, PUT the three pieces back to /backupsources/{id}.
// mutate receives entityInfo (the "connectorParams").
func updateSourceCredentials(ctx context.Context, c *client.Client, sourceID int64, mutate func(entityInfo map[string]any) error) error {
	var out map[string]any
	ep := fmt.Sprintf("/backupsources?allUnderHierarchy=true&entityId=%d&onlyReturnOneLevel=true", sourceID)
	if err := c.Do(ctx, "GET", "v1", ep, nil, &out); err != nil {
		return fmt.Errorf("reading source %d: %w", sourceID, err)
	}
	hier, _ := out["entityHierarchy"].(map[string]any)
	if hier == nil {
		return fmt.Errorf("source %d: response had no entityHierarchy", sourceID)
	}
	info, _ := dig(hier, "registeredEntityInfo", "connectorParams").(map[string]any)
	if info == nil {
		return fmt.Errorf("source %d: response had no registeredEntityInfo.connectorParams", sourceID)
	}
	if err := mutate(info); err != nil {
		return err
	}
	body := map[string]any{
		"entity":                 hier["entity"],
		"entityInfo":             info,
		"registeredEntityParams": dig(hier, "registeredEntityInfo", "registeredEntityParams"),
	}
	if err := c.Do(ctx, "PUT", "v1", fmt.Sprintf("/backupsources/%d", sourceID), body, nil); err != nil {
		return fmt.Errorf("updating source %d: %w", sourceID, err)
	}
	return nil
}

// sourceRegistered reports whether a root node with this ID is still registered.
func sourceRegistered(ctx context.Context, c *client.Client, env string, id int64) (bool, string, error) {
	var out map[string]any
	if err := c.Do(ctx, "GET", "v1", "protectionSources/registrationInfo?environments="+env, nil, &out); err != nil {
		return false, "", err
	}
	for _, n := range asSlice(out["rootNodes"]) {
		if got, ok := asInt64(dig(n, "rootNode", "id")); ok && got == id {
			return true, asString(dig(n, "rootNode", "name")), nil
		}
	}
	return false, "", nil
}

// unregisterSource is the call the community unregisterProtectionSource.ps1 makes.
func unregisterSource(ctx context.Context, c *client.Client, id int64) error {
	err := c.Do(ctx, "DELETE", "v1", fmt.Sprintf("protectionSources/%d", id), nil, nil)
	if err != nil && !client.IsNotFound(err) {
		return err
	}
	return nil
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}
