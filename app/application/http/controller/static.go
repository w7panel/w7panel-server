package controller

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	netpath "path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/w7panel/w7panel/common/helper"
	"github.com/w7panel/w7panel/common/service/artifacturl"
	"github.com/w7panel/w7panel/common/service/k8s"
	"github.com/w7panel/w7panel/common/service/k8s/appgroup"
	appmeta "github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"github.com/we7coreteam/w7-rangine-go/v2/src/http/controller"
)

type Static struct {
	controller.Abstract
}

const frontendSourceHeader = "X-Frontend-Source"

type frontendSource struct {
	ZpkURL          string
	ParentIdentifie string
	ParentVersion   string
	Ticket          string
}

func frontendSourceCacheKey(identifie, version string) string {
	return "frontend-source-" + identifie + "-" + version
}

func buildFrontendRemoteRequest(zpkURL, identifie, version, path string, source frontendSource) (string, string, url.Values) {
	remotePath := fmt.Sprintf("/zpk/respo/attach/frontend/%s/%s%s", identifie, version, path)
	remoteQuery := url.Values{}
	if source.ParentIdentifie != "" {
		remoteQuery.Set("parent_identifie", source.ParentIdentifie)
	}
	if source.ParentVersion != "" {
		remoteQuery.Set("parent_version", source.ParentVersion)
	}
	if source.Ticket != "" {
		remoteQuery.Set("ticket", source.Ticket)
	}

	remoteURL := strings.TrimRight(zpkURL, "/") + remotePath
	if encodedQuery := remoteQuery.Encode(); encodedQuery != "" {
		remoteURL += "?" + encodedQuery
	}
	return remotePath, remoteURL, remoteQuery
}

func (self Static) StaticInfo(http *gin.Context) {
	namespace := http.Query("namespace")
	if namespace == "" {
		namespace = "default"
	}
	identifie := http.Param("identifie")
	version := http.Query("version")
	releaseName := http.Query("releaseName")
	if strings.Contains(releaseName, "-root") {
		releaseName = strings.ReplaceAll(releaseName, "-root", "")
	}
	status := appgroup.DownStaticStatus(identifie, version, releaseName)
	// // token := http.MustGet("k8s_token").(string)
	// client, err := k8s.NewK8sClient().Channel(token)
	// if err != nil {
	// 	slog.Error("创建 k8s 客户端失败 static down", "error", err)
	// }
	client := k8s.NewK8sClient().Sdk // 面板分开后不需要 token 认证
	if namespace != "default" {
		var err error
		client, err = k8s.NewK8sClient().Channel(http.MustGet("k8s_token").(string))
		if err != nil {
			self.JsonResponseWithServerError(http, err)
			return
		}
	}

	// 通过 releaseName 查找 AppGroup，获取完整制品地址、回源根地址和 ticket 信息
	respoUrl := ""
	zpkUrl := ""
	ticket := ""
	proxyUrl := "/ui/microapp/" + identifie + "/" + version + "/index.html"
	if releaseName != "" && releaseName != "default" && client != nil {
		// sdk := k8s.NewK8sClient().Channel()
		group, err := appgroup.GetAppgroupUseSdk(releaseName, namespace, client)
		if err == nil {
			// 保留完整地址供制品 info 请求使用，不能丢弃订单等查询参数。
			respoUrl = group.Spec.Installation().ZpkUrl
			// 去掉 path 部分，只保留 scheme://host
			if parsedUrl, parseErr := url.Parse(respoUrl); parseErr == nil {
				parsedUrl.Path = ""
				parsedUrl.RawPath = ""
				parsedUrl.RawQuery = ""
				parsedUrl.Fragment = ""
				zpkUrl = parsedUrl.String()
			} else {
				zpkUrl = group.Spec.Installation().ZpkUrl
			}
			ticket = group.Annotations[appmeta.TicketAnnotation]
			if zpkUrl != "" {
				parentIdentifie := group.Spec.Identifie
				if parentIdentifie == "" {
					parentIdentifie = identifie
				}
				parentVersion := group.Status.Install.Version
				if parentVersion == "" {
					parentVersion = version
				}
				helper.Set(frontendSourceCacheKey(identifie, version), frontendSource{
					ZpkURL:          zpkUrl,
					ParentIdentifie: parentIdentifie,
					ParentVersion:   parentVersion,
					Ticket:          ticket,
				}, time.Hour*2)
			}
		}
	}
	if status == appgroup.DOWNLOAD_SUCCESS {
		proxyUrl = "/ui/microapp/" + identifie + "/" + version + "/index.html"
	}

	self.JsonResponseWithoutError(http, gin.H{
		"status":   status,
		"proxyUrl": proxyUrl,
		"zpkUrl":   zpkUrl,
		"respoUrl": respoUrl,
		// "ticket":   ticket,
	})
}

func (self Static) Download(http *gin.Context) {
	name := http.Param("name")
	namespace := http.Param("namespace")
	token := http.MustGet("k8s_token").(string)

	rootSdk := k8s.NewK8sClient().Sdk

	name = strings.ReplaceAll(name, "-root", "")

	appgroupObj, err := appgroup.GetAppgroupUseSdk(name, namespace, rootSdk)
	if err != nil {
		self.JsonResponseWithServerError(http, err)
		return
	}
	// useSdk := sdk
	// hasRoot := strings.Contains(name, "-root")
	// if hasRoot {
	// 	name = strings.ReplaceAll(name, "-root", "")
	// 	useSdk = rootSdk
	// }
	// appgroupObj, err := appgroup.GetAppgroupUseSdk(name, namespace, useSdk)
	// if err != nil {
	// 	// 尝试从root集群获取
	// 	if apierrors.IsNotFound(err) {
	// 		group, err := appgroup.GetAppgroupUseSdk(name, namespace, rootSdk)
	// 		if err != nil {
	// 			self.JsonResponseWithServerError(http, err)
	// 			return
	// 		}
	// 		appgroupObj = group
	// 		useSdk = rootSdk
	// 	} else {
	// 		self.JsonResponseWithServerError(http, err)
	// 		return
	// 	}
	// }

	sigClient, err := rootSdk.ToSigClient()
	if err != nil {
		slog.Warn("创建 MicroApp 客户端失败，静态资源下载回退父应用版本", "appgroup", appgroupObj.Name, "error", err)
	}
	appgroup.DownStatic(appgroupObj, sigClient, token)

}

// FrontendProxy 代理前端静态资源请求到远程制品库
// zpkUrl 和 ticket 从缓存获取
// URL: /ui/microapp/:identifie/:version/*path
// URL: /panel-api/v1/static/proxy/:identifie/:version/frontend/*path
// 代理到: {zpkUrl}/zpk/respo/attach/frontend/{identifie}/{version}/{path}?ticket={ticket}
func (self Static) FrontendProxy(ctx *gin.Context) {
	identifie := ctx.Param("identifie")
	version := ctx.Param("version")
	path := ctx.Param("path")

	if identifie == "" || version == "" {
		self.JsonResponseWithServerError(ctx, fmt.Errorf("identifie and version are required"))
		return
	}
	if path == "" {
		path = "/"
	}
	if path == "/" {
		path = "/index.html"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	ignoreLocal := os.Getenv("STATIC_IGNORE_LOCAL") == "true"

	if appgroup.DownStaticStatus(identifie, version, "") == appgroup.DOWNLOAD_SUCCESS && !ignoreLocal {
		microappPath := facade.Config.GetString("static.microapp_path")
		localFile, found, err := resolveMicroappLocalFile(microappPath, identifie, version, path)
		if err != nil {
			slog.Warn("invalid microapp local file request", "identifie", identifie, "version", version, "path", path, "error", err)
			ctx.String(http.StatusBadRequest, "invalid microapp path")
			return
		}
		if !found {
			ctx.String(http.StatusNotFound, "microapp file not found")
			return
		}
		ctx.Header(frontendSourceHeader, "local")
		// // 客户端支持 gzip 时压缩后返回，减少传输体积
		// if strings.Contains(ctx.GetHeader("Accept-Encoding"), "gzip") {
		// 	data, err := os.ReadFile(localFile)
		// 	if err != nil {
		// 		slog.Error("读取本地文件失败", "path", localFile, "error", err)
		// 		ctx.String(http.StatusInternalServerError, err.Error())
		// 		return
		// 	}
		// 	var buf bytes.Buffer
		// 	gz := gzip.NewWriter(&buf)
		// 	if _, err := gz.Write(data); err != nil {
		// 		slog.Error("gzip压缩失败", "error", err)
		// 		ctx.String(http.StatusInternalServerError, err.Error())
		// 		return
		// 	}
		// 	gz.Close()
		// 	ctx.Header("Content-Encoding", "gzip")
		// 	ctx.Data(http.StatusOK, http.DetectContentType(data), buf.Bytes())
		// 	return
		// }
		ctx.File(localFile)
		return
	}

	// 从缓存获取前端包所属的父制品；没有缓存时兼容旧路径中携带 base64url zpkUrl 的方式。
	source := frontendSource{
		ParentIdentifie: identifie,
		ParentVersion:   version,
	}
	if val, ok := helper.Get(frontendSourceCacheKey(identifie, version)); ok {
		if cachedSource, ok := val.(frontendSource); ok {
			source = cachedSource
		}
	}

	zpkUrl := strings.TrimRight(source.ZpkURL, "/")
	if zpkUrl == "" {
		slog.Error("zpkUrl为空")
		ctx.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "zpkUrl is empty"})
		return
	}
	if _, err := artifacturl.Validate(ctx.Request.Context(), zpkUrl); err != nil {
		slog.Warn("blocked untrusted frontend artifact origin", "identifie", identifie, "error", err)
		ctx.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "invalid frontend artifact source"})
		return
	}

	// 从缓存获取 ticket
	// ticket := ""
	// if val, ok := helper.Get("frontend-ticket-" + identifie); ok {
	// 	ticket = val.(string)
	// }

	// 构造远程 URL
	remotePath, remoteUrlStr, remoteQuery := buildFrontendRemoteRequest(zpkUrl, identifie, version, path, source)

	remoteUrl, err := url.Parse(remoteUrlStr)
	if err != nil {
		slog.Error("解析远程URL失败", "url", remoteUrlStr, "error", err)
		self.JsonResponseWithServerError(ctx, err)
		return
	}

	slog.Info("前端资源回源代理",
		"identifie", identifie,
		"version", version,
		"path", path,
		"remote", remoteUrlStr,
	)

	// 阻止后续中间件
	ctx.Abort()

	proxy := httputil.NewSingleHostReverseProxy(remoteUrl)
	proxy.Director = func(req *http.Request) {
		req.Host = remoteUrl.Host
		req.URL.Scheme = remoteUrl.Scheme
		req.URL.Host = remoteUrl.Host
		req.URL.Path = remotePath
		req.URL.RawPath = ""
		acceptEncoding := req.Header.Get("Accept-Encoding")
		if acceptEncoding != "" {
			req.Header.Del("Accept-Encoding")
			req.Header.Add("Accept-Encoding", "gzip")
		}

		req.URL.RawQuery = remoteQuery.Encode()
	}
	proxy.ModifyResponse = func(res *http.Response) error {
		res.Header.Del("Access-Control-Allow-Origin")
		res.Header.Set(frontendSourceHeader, "proxy")
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.Error("前端资源代理错误", "error", err, "path", r.URL.Path)
		w.Header().Set(frontendSourceHeader, "proxy")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(fmt.Sprintf(`{"code":502,"error":"%s"}`, err.Error())))
	}

	defer func() {
		if r := recover(); r != nil {
			slog.Error("Recovered from panic in frontend proxy", "error", r)
		}
	}()

	proxy.ServeHTTP(ctx.Writer, ctx.Request)
}

func resolveMicroappLocalFile(microappPath, identifie, version, requestPath string) (string, bool, error) {
	baseDir := filepath.Join(microappPath, identifie, version)
	localPath, err := cleanMicroappRequestPath(requestPath)
	if err != nil {
		return "", false, err
	}
	if localPath == "" {
		localPath = "index.html"
	}

	target, err := joinMicroappLocalPath(baseDir, localPath)
	if err != nil {
		return "", false, err
	}
	if !microappFileExists(target) {
		return "", false, nil
	}

	return target, true, nil
}

func cleanMicroappRequestPath(requestPath string) (string, error) {
	for _, segment := range strings.Split(strings.ReplaceAll(requestPath, "\\", "/"), "/") {
		if segment == ".." {
			return "", fmt.Errorf("path contains parent directory segment")
		}
	}
	cleanPath := netpath.Clean("/" + requestPath)
	return strings.TrimPrefix(cleanPath, "/"), nil
}

func joinMicroappLocalPath(baseDir, localPath string) (string, error) {
	if strings.Contains(localPath, "\x00") {
		return "", fmt.Errorf("path contains NUL byte")
	}

	target := filepath.Join(baseDir, filepath.FromSlash(localPath))
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes microapp directory")
	}

	return targetAbs, nil
}

func microappFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
