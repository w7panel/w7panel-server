package types

import (
	"regexp"
	"strings"

	"github.com/w7panel/w7panel/common/helper"
)

var startParamReferencePattern = regexp.MustCompile(`%([^%]+)%`)

// GetStartParamSource applies the installation UI identifier normalization only
// when resolving parameter references within this artifact.
func (p *ManifestPackage) GetStartParamSource(moduleName string) *ManifestPackage {
	if source := p.GetChildren(moduleName); source != nil {
		return source
	}
	normalize := func(name string) string {
		return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "_", "-")
	}
	name := normalize(moduleName)
	if name == "" {
		return nil
	}
	if name == normalize(p.Manifest.Application.Identifie) {
		return p
	}
	for _, child := range p.Children {
		if child != nil && name == normalize(child.Manifest.Application.Identifie) {
			return child
		}
	}
	return nil
}

// Keep the declaration separately from installed values, as the installation UI
// does with values_text/value. Internal references can use either name or alias.
func (p *ManifestPackage) rememberStartParamTemplates() {
	if p.startParamTemplates == nil {
		p.startParamTemplates = make(map[string]string)
	}
	for _, param := range p.Manifest.Platform.StartParams {
		if _, exists := p.startParamTemplates[param.Name]; !exists {
			p.startParamTemplates[param.Name] = param.ValuesText
		}
	}
}

// PrepareStartParams fills defaults and derives native installation options for
// every caller. Parameter references are resolved after all app inputs are applied.
func (pack *ManifestPackage) PrepareStartParams(options []InstallOption, username string) {
	for i := range options {
		option := &options[i]
		manifest := pack.GetChildren(option.Identifie)
		if manifest == nil || option.Replicas == 0 {
			continue
		}
		manifest.ReplaceDefault(username)
		values := map[string]string{}
		for _, env := range option.EnvKv {
			values[env.Name] = env.Value
		}
		if option.PvcName == "" && manifest.Manifest.Platform.Container.RequirePvc {
			option.PvcName = values["PVC_NAME"]
		}
		inferGroups := len(option.DomainGroups) == 0
		for _, param := range manifest.Manifest.Platform.StartParams {
			value, supplied := values[param.Name]
			if !supplied {
				continue
			}
			if param.Name == "PVC_NAME" && param.ValuesText == "%PVC_NAME%" && option.PvcName == "" {
				option.PvcName = value
			}
			if param.ModuleName != "" {
				continue
			}
			switch param.ValuesText {
			case "%DOMAIN_HOST%", "%DOMAIN_URL%", "%DOMAIN_SSL_URL%":
				parsed, ok := helper.ParseDomainURL(value, "http://")
				host := ""
				if ok && !strings.Contains(strings.ToUpper(value), "%DOMAIN_") {
					host = strings.ToLower(parsed.Host)
				}
				ssl := strings.HasPrefix(strings.ToLower(value), "https://") || param.ValuesText == "%DOMAIN_SSL_URL%"
				if option.IngressHost == "" {
					option.IngressHost, option.IngressForceHttps = host, ssl
				}
				if inferGroups {
					for _, group := range manifest.Manifest.Platform.Ingress {
						if group.DomainParam == param.Name && len(group.Routes) > 0 {
							option.DomainGroups = append(option.DomainGroups, DomainBinding{Param: param.Name, Host: host, AutoSSL: ssl})
						}
					}
				}
			}
		}
	}
}

// getInstallEnvs keeps artifact references authoritative while retaining the
// existing domain form conversion and external dependency values from the UI.
func (pack *ManifestPackage) getInstallEnvs(manifest *ManifestPackage, inputs []EnvKv) []EnvKv {
	result := make([]EnvKv, 0, len(inputs))
	for _, input := range inputs {
		param := manifest.GetKey(input.Name)
		if param.ModuleName != "" && pack.GetStartParamSource(param.ModuleName) != nil &&
			param.ValuesText != "%DOMAIN_URL%" && param.ValuesText != "%DOMAIN_SSL_URL%" && param.ValuesText != "%DOMAIN_HOST%" {
			continue
		}
		result = append(result, input)
	}
	return result
}

// ReplaceStartParams also applies a resolved internal PVC reference to the
// native installation option when the caller has not selected a PVC explicitly.
func (p *PackageApp) ReplaceStartParams(suffix string, root *ManifestPackage, namespace string) string {
	result := p.ManifestPackage.ReplaceStartParams(suffix, root, namespace)
	param := p.GetKey("PVC_NAME")
	if p.PvcName == "" && param.ModuleName != "" && root.GetStartParamSource(param.ModuleName) != nil &&
		param.ValuesText != "%PVC_NAME%" {
		p.PvcName = param.ValuesText
	}
	return result
}

// putInstallEnvs exposes the selected native PVC to internal parameter references,
// including Console formulas where PVC_NAME is represented by requirepvc.
func (p *ManifestPackage) putInstallEnvs(option *InstallOption) {
	p.PutEnvs(option.EnvKv)
	if option.PvcName == "" {
		return
	}
	if p.GetKey("PVC_NAME").Name != "" {
		p.PutKv(EnvKv{Name: "PVC_NAME", Value: option.PvcName})
	} else if p.Manifest.Platform.Container.RequirePvc {
		p.Manifest.Platform.StartParams = append(p.Manifest.Platform.StartParams, StartParams{Name: "PVC_NAME", ValuesText: option.PvcName})
	}
}

func (p *ManifestPackage) PutKv(kv EnvKv) {
	p.rememberStartParamTemplates()
	for i, param := range p.Manifest.Platform.StartParams {
		if param.Name == kv.Name {
			p.Manifest.Platform.StartParams[i].ValuesText = kv.Value
		}
	}
}

func (p *ManifestPackage) PutEnvs(kv []EnvKv) {
	for _, param := range kv {
		p.PutKv(param)
	}
}

func (p *ManifestPackage) GetKey(key string) StartParams {
	params := p.Manifest.Platform.StartParams
	for _, param := range params {
		if param.Name == key {
			return param
		}
	}
	var emptyParam StartParams
	return emptyParam
}

// ReplaceStartParams resolves only references inside this artifact. External
// dependency values are supplied by the installation UI and remain unchanged.
func (p *ManifestPackage) ReplaceStartParams(suffix string, root *ManifestPackage, namespace string) string {
	p.rememberStartParamTemplates()
	type parameterKey struct {
		app   *ManifestPackage
		index int
	}
	resolving := make(map[parameterKey]bool)
	var resolve func(*ManifestPackage, int) string
	resolve = func(app *ManifestPackage, index int) string {
		param := app.Manifest.Platform.StartParams[index]
		key := parameterKey{app, index}
		if param.ModuleName == "" || resolving[key] {
			return param.ValuesText
		}
		source := root.GetStartParamSource(param.ModuleName)
		if source == nil {
			return param.ValuesText
		}
		source.rememberStartParamTemplates()
		resolving[key] = true
		defer delete(resolving, key)
		value := param.ValuesText
		if !startParamReferencePattern.MatchString(value) {
			// Domain/default conversion may already have resolved a declared
			// placeholder. Keep that result instead of inventing a new reference.
			if startParamReferencePattern.MatchString(app.startParamTemplates[param.Name]) {
				return value
			}
			value = "%" + param.Name + "%"
		}
		value = strings.ReplaceAll(value, "%HOST%", source.GetSvcName(suffix, namespace))
		value = strings.ReplaceAll(value, "%PORT%", source.GetFirstPort())
		return startParamReferencePattern.ReplaceAllStringFunc(value, func(placeholder string) string {
			name := strings.TrimSpace(placeholder[1 : len(placeholder)-1])
			// Match the UI: an explicit parameter name takes precedence over aliases.
			for i, field := range source.Manifest.Platform.StartParams {
				if strings.TrimSpace(field.Name) == name {
					return resolve(source, i)
				}
			}
			for i, field := range source.Manifest.Platform.StartParams {
				if source.startParamTemplates[field.Name] == "%"+name+"%" {
					return resolve(source, i)
				}
			}
			return placeholder
		})
	}
	values := make([]string, len(p.Manifest.Platform.StartParams))
	for i := range p.Manifest.Platform.StartParams {
		values[i] = resolve(p, i)
	}
	for i, value := range values {
		p.Manifest.Platform.StartParams[i].ValuesText = value
	}
	return ""
}
func (p *ManifestPackage) ReplaceDefault(saName string) {
	p.rememberStartParamTemplates()
	params := p.Manifest.Platform.StartParams
	for i, param := range params {
		valuesTxt := param.ValuesText
		valuesTxt = strings.ReplaceAll(valuesTxt, "%USERNAME%", saName)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%RANDOM%", helper.RandomString(10))
		valuesTxt = strings.ReplaceAll(valuesTxt, "%LARAVEL_APP_KEY%", helper.LaravelAppKey(32))
		p.Manifest.Platform.StartParams[i].ValuesText = valuesTxt
	}
	envs := p.Manifest.Platform.Container.Env
	for k, env := range envs {
		valuesTxt := env.Value
		valuesTxt = strings.ReplaceAll(valuesTxt, "%USERNAME%", saName)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%RANDOM%", helper.RandomString(10))
		valuesTxt = strings.ReplaceAll(valuesTxt, "%LARAVEL_APP_KEY%", helper.LaravelAppKey(32))
		p.Manifest.Platform.Container.Env[k].Value = valuesTxt
	}
}
func (p *ManifestPackage) ReplaceCommon(host string) {
	p.rememberStartParamTemplates()
	params := p.Manifest.Platform.StartParams
	for i, param := range params {
		valuesTxt := param.ValuesText
		// Artifact start parameters are Helm values, regardless of application type.
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_URL%", host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_SSL_URL%", host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_HOST%", host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%RANDOM%", helper.RandomString(10))
		valuesTxt = strings.ReplaceAll(valuesTxt, "%LARAVEL_APP_KEY%", helper.LaravelAppKey(32))
		p.Manifest.Platform.StartParams[i].ValuesText = valuesTxt
	}
	envs := p.Manifest.Platform.Container.Env
	for k, env := range envs {
		valuesTxt := env.Value
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_URL%", "http://"+host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_SSL_URL%", "https://"+host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%DOMAIN_HOST%", host)
		valuesTxt = strings.ReplaceAll(valuesTxt, "%RANDOM%", helper.RandomString(10))
		valuesTxt = strings.ReplaceAll(valuesTxt, "%LARAVEL_APP_KEY%", helper.LaravelAppKey(32))
		p.Manifest.Platform.Container.Env[k].Value = valuesTxt
	}
}

func (p *ManifestPackage) ReplaceVal(fval string, startParams []StartParams) string {
	newval := fval
	for _, param := range startParams {
		val := param.ValuesText
		key := param.Name
		newval = strings.ReplaceAll(newval, "%"+key+"%", val)
	}
	return newval
}
