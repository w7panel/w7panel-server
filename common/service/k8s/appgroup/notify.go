package appgroup

import (
	"errors"
	"net/url"

	"github.com/w7panel/w7panel/common/helper"
	v1alpha1 "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
)

func NeedNotifyInstalled(group *v1alpha1.AppGroup) bool {
	return group.Annotations[v1alpha1.TicketAnnotation] != "" && group.Annotations[v1alpha1.NotifyInstalledAnnotation] != "true"
}

func NotifyInstalled(group *v1alpha1.AppGroup) error {
	if !NeedNotifyInstalled(group) {
		return nil
	}
	zpkUrl := group.Spec.Installation().ZpkUrl
	uri, err := url.Parse(zpkUrl)
	if err != nil {
		return err
	}
	uri.Path = "/zpk/respo/install/complete-notify"
	err = notify(uri.String(), group)
	if err != nil {
		return err
	}
	return err
}

func NotifyDeleted(group *v1alpha1.AppGroup) error {
	if group.Annotations[v1alpha1.TicketAnnotation] == "" {
		return nil
	}
	zpkUrl := group.Spec.Installation().ZpkUrl
	uri, err := url.Parse(zpkUrl)
	if err != nil {
		return err
	}
	uri.Path = "/zpk/respo/uninstall/complete-notify"
	err = notify(uri.String(), group)
	if err != nil {

		return err
	}
	return err
}

func notify(url string, group *v1alpha1.AppGroup) error {
	data := map[string]string{
		"ticket":          group.Annotations[v1alpha1.TicketAnnotation],
		"panel_device_sn": panelDeviceSN(),
		"panel_url":       panelURL(group),
	}
	res, err := helper.RetryHttpClient().R().SetFormData(data).Post(url)
	if err != nil {
		return err
	}
	if res.StatusCode() != 200 {
		return errors.New("appgroup notify error")
	}
	return err
}

func panelDeviceSN() string {
	return ""
}

func panelURL(group *v1alpha1.AppGroup) string {
	if group == nil || group.Annotations == nil {
		return ""
	}
	return group.Annotations[v1alpha1.PanelInstallURLAnnotation]
}
