package v1alpha1

import "strings"

const (
	AddonPrefix               = "addon.w7panel.com/"
	AppPrefix                 = "app.w7panel.com/"
	AddonParentAnnotation     = AddonPrefix + "parent"
	MetadataPrefix            = "w7panel.com/"
	AddonTypeLabel            = MetadataPrefix + "addon-type"
	CoreAppLabel              = AddonPrefix + "core-app"
	DenyDeleteLabel           = AddonPrefix + "deny-delete"
	OfficialAppLabel          = AddonPrefix + "official-app"
	IdentifieLabel            = MetadataPrefix + "identifie"
	ParentLabel               = MetadataPrefix + "parent"
	AttributeAnnotation       = AddonPrefix + "app-attribute"
	ParentRootAnnotation      = MetadataPrefix + "parent-root"
	TicketAnnotation          = MetadataPrefix + "ticket"
	NotifyInstalledAnnotation = MetadataPrefix + "notify-installed"
	PanelInstallURLAnnotation = MetadataPrefix + "panel-install-url"
	DomainsAnnotation         = MetadataPrefix + "domains"
	DefaultDomainAnnotation   = MetadataPrefix + "default-domain"
)

// SetAppAttributes copies only the three switches and app-attribute shared by AppGroup and Helm.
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

// IsPodAnnotation selects runtime fields declared in application.annotation.
func IsPodAnnotation(key string) bool {
	switch key {
	case "sysbox/rootfs-rw-layer", "kubernetes.io/ingress-bandwidth", "kubernetes.io/egress-bandwidth":
		return true
	}
	return strings.HasPrefix(key, AppPrefix)
}
