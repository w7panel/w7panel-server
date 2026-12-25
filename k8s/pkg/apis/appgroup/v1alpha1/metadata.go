package v1alpha1

import "strings"

const (
	AddonPrefix               = "addon.w7panel.com/"
	AppPrefix                 = "app.w7panel.com/"
	AddonParentAnnotation     = AddonPrefix + "parent"
	MetadataPrefix            = "w7panel.com/"
	AddonTypeLabel            = MetadataPrefix + "addon-type"
	CoreAppLabel              = MetadataPrefix + "core-app"
	DenyDeleteLabel           = MetadataPrefix + "deny-delete"
	IdentifieLabel            = MetadataPrefix + "identifie"
	ParentLabel               = MetadataPrefix + "parent"
	AttributeAnnotation       = AddonPrefix + "app-attribute"
	ParentRootAnnotation      = MetadataPrefix + "parent-root"
	TicketAnnotation          = AddonPrefix + "ticket"
	NotifyInstalledAnnotation = AddonPrefix + "notify-installed"
	PanelInstallURLAnnotation = AddonPrefix + "panel-install-url"
	DomainsAnnotation         = MetadataPrefix + "domains"
	DefaultDomainAnnotation   = MetadataPrefix + "default-domain"
)

// InstallCallback reads the current installation. Synthetic parents have no callback.
func (g *AppGroup) InstallCallback() (ticket, panelURL string, notified bool) {
	a := g.Annotations
	if a[ParentRootAnnotation] == "true" || a[TicketAnnotation] == "" {
		return "", "", false
	}
	return a[TicketAnnotation], a[PanelInstallURLAnnotation], a[NotifyInstalledAnnotation] == "true"
}

func (g *AppGroup) MarkInstallNotified() {
	if ticket, _, _ := g.InstallCallback(); ticket != "" {
		g.Annotations[NotifyInstalledAnnotation] = "true"
	}
}

// SetAppAttributes copies only the two switches and app-attribute shared by AppGroup and Helm.
func SetAppAttributes(source, labels, annotations map[string]string) {
	for _, key := range []string{CoreAppLabel, DenyDeleteLabel} {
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
