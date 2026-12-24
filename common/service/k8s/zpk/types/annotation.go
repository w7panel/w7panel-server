package types

import appv1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"

const (
	ResourceManifestType = appv1.AddonPrefix + "manifest-type"
	ResourceStartParams  = appv1.AddonPrefix + "start-params"
	ResourceStaticURL    = appv1.MetadataPrefix + "static-url"

	HelmSource        = appv1.MetadataPrefix + "source"
	HelmRepositoryURL = appv1.MetadataPrefix + "repository-url"
	HelmChartName     = appv1.MetadataPrefix + "chart-name"
	HelmTitle         = appv1.MetadataPrefix + "title"
	// Standalone charts can declare a ZPK address independently of their homepage.
	HelmZpkURL = appv1.MetadataPrefix + "zpk-url"
)
