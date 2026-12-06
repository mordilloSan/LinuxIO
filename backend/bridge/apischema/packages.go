package apischema

type AutoUpdateFrequency string
type AutoUpdateScope string
type AutoUpdateRebootPolicy string
type AutoUpdateBackend string
type AutoUpdateNotify string

type AutoUpdateOptions struct {
	DownloadOnly    bool                   `json:"download_only"`
	Enabled         bool                   `json:"enabled"`
	ExcludePackages []string               `json:"exclude_packages"`
	ExtraOrigins    []string               `json:"extra_origins"`
	Frequency       AutoUpdateFrequency    `json:"frequency"`
	Notify          AutoUpdateNotify       `json:"notify"`
	NotifyAvailable bool                   `json:"notify_available"`
	RebootPolicy    AutoUpdateRebootPolicy `json:"reboot_policy"`
	Scope           AutoUpdateScope        `json:"scope"`
}

type AutoUpdateOptionSupport struct {
	DownloadOnly    bool                     `json:"download_only"`
	ExcludePackages bool                     `json:"exclude_packages"`
	ExtraOrigins    bool                     `json:"extra_origins"`
	Frequencies     []AutoUpdateFrequency    `json:"frequencies"`
	NotifyAvailable bool                     `json:"notify_available"`
	NotifyPolicies  []AutoUpdateNotify       `json:"notify_policies"`
	RebootPolicies  []AutoUpdateRebootPolicy `json:"reboot_policies"`
	Scopes          []AutoUpdateScope        `json:"scopes"`
}

// RefreshCacheRequest says who asked for a refresh of the package sources.
type RefreshCacheRequest struct {
	// Background is set by the page when nobody pressed Refresh Sources. A
	// refresh that fails then answers with RefreshError, where one asked for
	// by hand fails as its job, with the alert a failed job raises.
	Background bool `json:"background,omitempty"`
}

// RefreshCacheResult is what a refresh of the package sources found.
type RefreshCacheResult struct {
	// RefreshError is why a background refresh failed; nothing was
	// refreshed.
	RefreshError string `json:"refresh_error,omitempty"`
	// OwnRepositoryError is the package manager's reason when the refresh
	// went through and LinuxIO's own repository still could not be read, so
	// that no LinuxIO update is listed; empty when it was read and on a host
	// without that repository.
	OwnRepositoryError string `json:"own_repository_error,omitempty"`
}

// AutoUpdateOrigin is a package repository that can be opted into automatic
// updates on top of the distribution scope.
type AutoUpdateOrigin struct {
	Label   string `json:"label"`
	Pattern string `json:"pattern"`
}

type AutoUpdateState struct {
	AvailableOrigins []AutoUpdateOrigin      `json:"available_origins,omitempty"`
	Backend          AutoUpdateBackend       `json:"backend"`
	CanConfigure     bool                    `json:"can_configure"`
	Notes            []string                `json:"notes,omitempty"`
	Options          AutoUpdateOptions       `json:"options"`
	Support          AutoUpdateOptionSupport `json:"support"`
}

type UpgradeItem struct {
	Package string `json:"package"`
	Version string `json:"version,omitempty"`
}

type UpdateHistoryRow struct {
	Date     string        `json:"date"`
	Upgrades []UpgradeItem `json:"upgrades"`
}

type InstallCapabilityResult struct {
	Available bool    `json:"available"`
	Error     *string `json:"error,omitzero"`
	Warning   *string `json:"warning,omitzero"`
}

type Update struct {
	Changelog string `json:"changelog"`
	// Homepage is the package's project address, given by
	// updates.get_update_detail when the update has no changelog.
	Homepage  string   `json:"homepage,omitempty"`
	CVE       []string `json:"cve"`
	InfoEnum  uint32   `json:"info_enum"`
	Issued    string   `json:"issued"`
	PackageID string   `json:"package_id"`
	Restart   int      `json:"restart"`
	State     int      `json:"state"`
	Summary   string   `json:"summary"`
	Version   string   `json:"version"`
}

type OfflineUpdatesResponse struct {
	Status *string `json:"status,omitzero"`
	Error  *string `json:"error,omitzero"`
}

type PackageUpdateRequest struct {
	PackageIDs []string `json:"packageIds"`
}

type CapabilityRequest struct {
	Capability string `json:"capability"`
}

type PackageIDRequest struct {
	PackageID string `json:"packageId"`
}
