package v1alpha1

const (
	MetadataPrefix            = "w7panel.com/"
	AddonTypeLabel            = MetadataPrefix + "addon-type"
	CoreAppLabel              = MetadataPrefix + "core-app"
	DenyDeleteLabel           = MetadataPrefix + "deny-delete"
	OfficialAppLabel          = MetadataPrefix + "official-app"
	IdentifieLabel            = MetadataPrefix + "identifie"
	ParentLabel               = MetadataPrefix + "parent"
	AttributeAnnotation       = MetadataPrefix + "app-attribute"
	ParentRootAnnotation      = MetadataPrefix + "parent-root"
	TicketAnnotation          = MetadataPrefix + "ticket"
	NotifyInstalledAnnotation = MetadataPrefix + "notify-installed"
	PanelInstallURLAnnotation = MetadataPrefix + "panel-install-url"
	DomainsAnnotation         = MetadataPrefix + "domains"
	DefaultDomainAnnotation   = MetadataPrefix + "default-domain"
)

// SetAppAttributes copies the independent switches and preserves extension data verbatim.
// Helm Chart metadata stores both in the same annotation map.
func SetAppAttributes(source, labels, annotations map[string]string) {
	for _, key := range []string{CoreAppLabel, DenyDeleteLabel, OfficialAppLabel} {
		if source[key] == "true" {
			labels[key] = "true"
		}
	}
	if raw := source[AttributeAnnotation]; raw != "" {
		annotations[AttributeAnnotation] = raw
	}
}
