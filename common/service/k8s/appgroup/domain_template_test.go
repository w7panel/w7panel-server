package appgroup

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	api "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func TestDomainTemplate(t *testing.T) {
	group := &api.AppGroup{}
	require.NoError(t, ValidateGroup(group))
	group.Spec.Network = &api.NetworkSpec{}
	for _, template := range []string{"", "*.sss.w7.com", "abc.*.w7.com", "app-*.w7.com", "a*b.example"} {
		group.Spec.Network.DomainTemplate = template
		require.NoError(t, ValidateGroup(group), template)
	}
	for _, template := range []string{"**.w7.com", "a.*.*", "w7.com", "*.w7.com/", "http://*.example", "*..com", "a.*-.com", strings.Repeat("a", 63) + "*.com"} {
		group.Spec.Network.DomainTemplate = template
		require.ErrorContains(t, ValidateGroup(group), "domainTemplate", template)
	}
	for _, tc := range []struct {
		template, host string
		ok             bool
	}{
		{"", "*.w7.com", true}, {"*.sss.w7.com", "demo.sss.w7.com", true},
		{"abc.*.w7.com", "abc.demo-2.w7.com", true}, {"app-*.w7.com", "app-demo.w7.com", true},
		{"abc.*.w7.com", "abc.a.b.w7.com", false}, {"abc.*.w7.com", "abc..w7.com", false},
		{"abc.*.w7.com", "xyz.abc.d.w7.com", false}, {"*.w7.com", "x.w7.com.evil", false},
		{"*.w7.com", "*.w7.com", false}, {"*.w7.com", "-abc.w7.com", false},
		{"app-*.w7.com", "app-" + strings.Repeat("x", 60) + ".w7.com", false},
		{"*.*.com", "test.w7.com", false}, {"*.w7.com", "", false},
	} {
		require.Equal(t, tc.ok, ValidateDomainHost(tc.template, tc.host) == nil, "%s %s", tc.template, tc.host)
	}
}
