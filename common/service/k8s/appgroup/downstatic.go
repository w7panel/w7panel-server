package appgroup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/w7panel/w7panel/common/helper"
	microappservice "github.com/w7panel/w7panel/common/service/k8s/microapp"
	"github.com/w7panel/w7panel/k8s/pkg/apis/appgroup/v1alpha1"
	microappv1 "github.com/w7panel/w7panel/k8s/pkg/apis/microapp/v1alpha1"
	"github.com/we7coreteam/w7-rangine-go/v2/pkg/support/facade"
	"k8s.io/apimachinery/pkg/util/yaml"
	sig "sigs.k8s.io/controller-runtime/pkg/client"
)

type ZpkInfo struct {
	Code  int    `json:"code"`
	Error string `json:"error"`
	Data  Data   `json:"data"`
}
type Version struct {
	ID          int       `json:"id"`
	FormulaID   int       `json:"formula_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// https://zpk.fan.b2.sz.w7.com/zpk/respo/info/nginx_test
type Manifest struct {
	Application struct {
		Identifie string `json:"identifie"`
	}
	V   int64 `json:"v"`
	Web struct {
		Type   string `json:"type"`
		ZipURL string `json:"url"` //示例值: file:///Storage/202601/479d272753da0495156a8e5c1b12d2b6.zip
	} `json:"web"`
}
type Data struct {
	ManifestStr string `json:"manifest"`
	Manifest    Manifest
	Version     Version           `json:"version"`
	ZipURL      string            `json:"zip_url"`
	HelmUrl     string            `json:"helm_url"`
	WebZipURL   map[string]string `json:"webzip_url"`

	ReleaseName string `json:"app_name"` //控制台接口用这个字段
}

const (
	staticDownloadCacheKey = "static-download-"
	DOWNLOADING            = "downloading"      //下载中
	DOWNLOAD_SUCCESS       = "download_success" //下载成功
	NO_DOWN                = "no_download"      //未下载
)

// 并发控制锁，防止同一应用重复下载解压
var (
	downloadMutex sync.Map // key: releaseName+version, value: *sync.Mutex
)

// getDownloadMutex 获取指定应用的下载锁
func getDownloadMutex(key string) *sync.Mutex {
	actual, _ := downloadMutex.LoadOrStore(key, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// releaseDownloadMutex 释放下载锁并清理
func releaseDownloadMutex(key string) {
	downloadMutex.Delete(key)
}

func DownStaticStatus(identifie, version, releaseName string) string {
	if version != "" {
		if hasStaticFrontendEntry(StaticFrontendCacheDir(identifie, version)) {
			return DOWNLOAD_SUCCESS
		}
		identifie = strings.ReplaceAll(identifie, "_", "-")
		if helper.Check(staticDownloadCacheKey+identifie+version, DOWNLOADING) {
			return DOWNLOADING
		}
		return NO_DOWN
	}
	cacheKey := staticDownloadCacheKey + releaseName
	if val, ok := helper.Get(cacheKey); ok {
		return val.(string)
	}
	if hasCompleteMarker(microappCacheRoot(), releaseName) {
		helper.Set(cacheKey, DOWNLOAD_SUCCESS, time.Hour*24)
		return DOWNLOAD_SUCCESS
	}
	return NO_DOWN
}

// StaticFrontendCacheDir returns the version directory after a completed extraction.
func StaticFrontendCacheDir(identifie, version string) string {
	return staticFrontendCacheDir(microappCacheRoot(), strings.ReplaceAll(identifie, "_", "-"), version)
}

func staticFrontendCacheDir(root, identifie, version string) string {
	if !hasCompleteMarker(root, identifie, version) {
		return ""
	}
	return filepath.Join(root, identifie, version)
}

func hasStaticFrontendEntry(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "index.html"))
	return err == nil && info.Mode().IsRegular()
}

const completeMarkerName = ".w7panel-cache-complete"

func microappCacheRoot() string {
	if path := os.Getenv("MICROAPP_PATH"); path != "" {
		return path
	}
	return facade.Config.GetString("static.microapp_path")
}

func completeMarkerPath(root string, parts ...string) (string, error) {
	if root == "" {
		return "", errors.New("microapp cache path is empty")
	}
	path := root
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\\`) {
			return "", fmt.Errorf("invalid microapp cache path component: %q", part)
		}
		path = filepath.Join(path, part)
	}
	return filepath.Join(path, completeMarkerName), nil
}

func hasCompleteMarker(root string, parts ...string) bool {
	path, err := completeMarkerPath(root, parts...)
	if err != nil {
		return false
	}
	content, err := os.ReadFile(path)
	return err == nil && string(content) == "ok"
}

func writeCompleteMarker(root string, parts ...string) error {
	path, err := completeMarkerPath(root, parts...)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte("ok"), 0644)
}
func DownStatic(appgroup *v1alpha1.AppGroup, microAppClient sig.Client, panelToken string) {
	downEnv := os.Getenv("STATIC_DOWN_ENABLED")
	if downEnv != "true" {
		slog.Info("静态资源下载未开启")
		return
	}
	// frontTypeStr, ok := appgroup.Annotations["w7.cc/front-type"]
	// if !ok {
	// 	return
	// }
	// if strings.Contains(frontTypeStr, "thirdparty_cd") {
	// go k3k.SyncDownStatic(appgroup.Name, appgroup.Spec.Installation().ZpkUrl)
	// 去掉front-type 判断
	frontendVersions := map[string]string{}
	if microAppClient != nil {
		namespace := appgroup.Namespace
		if namespace == "" {
			namespace = "default"
		}
		microApps := &microappv1.MicroAppList{}
		err := microAppClient.List(
			context.Background(),
			microApps,
			sig.InNamespace(namespace),
			sig.MatchingLabels{"w7panel.com/group-name": appgroup.Name},
		)
		if err != nil {
			slog.Warn("查询 AppGroup MicroApp 失败，静态资源下载回退父应用版本", "appgroup", appgroup.Name, "error", err)
		} else {
			for _, microApp := range microApps.Items {
				identifie := strings.ReplaceAll(microApp.Labels["w7panel.com/identifie"], "_", "-")
				version := strings.TrimSpace(microApp.Labels["w7panel.com/version"])
				if identifie != "" && version != "" {
					frontendVersions[identifie] = version
				}
			}
		}
	}
	if err := fetchWebZipAndDownload(appgroup.Spec.Installation().ZpkUrl, appgroup.Name, appgroup.Status.Install.Version, frontendVersions, panelToken); err != nil {
		slog.Error("下载静态资源失败", "appgroup", appgroup.Name, "error", err)
	}
	// }
}

func DownStaticGo(zpkurl, name, version string) {
	go func() {
		if err := fetchWebZipAndDownload(zpkurl, name, version, nil, ""); err != nil {
			slog.Error("下载静态资源失败", "appgroup", name, "error", err)
		}
	}()
}
func fetchWebZipAndDownload(zpkUrl string, releaseName, version string, frontendVersions map[string]string, panelToken string) error {
	req := helper.RetryHttpClient().R()
	microappservice.SetCloudAccessTokenHeader(req, panelToken)
	source, err := url.Parse(zpkUrl)
	if err != nil {
		return err
	}
	// Replace stale URL pins instead of appending a second version.
	query := source.Query()
	query.Del("cur_version")
	if version != "" {
		query.Set("version", version)
	} else {
		query.Del("version")
	}
	source.RawQuery = query.Encode()
	resp, err := req.Get(source.String())
	if err != nil {
		return err
	}

	defer resp.RawBody().Close()
	if resp.StatusCode() != http.StatusOK {
		return errors.New(resp.String())
	}

	body := resp.Body()
	var zpkInfo ZpkInfo
	if err := json.Unmarshal(body, &zpkInfo); err != nil {
		return err
	}
	if zpkInfo.Code != 0 {
		return errors.New(zpkInfo.Error)
	}
	manifestJson, err := yaml.ToJSON([]byte(zpkInfo.Data.ManifestStr))
	if err != nil {
		return err
	}
	var manifest Manifest
	if err := json.Unmarshal([]byte(manifestJson), &manifest); err != nil {
		return err
	}
	zpkInfo.Data.Manifest = manifest
	webzipUrl := zpkInfo.Data.WebZipURL
	if len(webzipUrl) > 0 {
		return downStaticMap(webzipUrl, frontendVersions, releaseName, microappCacheRoot(), version)
	}
	return nil
	// if zpkInfo.Data.Manifest.V <= 1 {
	// 	webzipUrl := zpkInfo.Data.WebZipURL
	// 	microappPath := facade.Config.GetString("static.microapp_path")
	// 	if len(webzipUrl) > 0 {
	// 		DownStaticMap(webzipUrl, releaseName, microappPath)
	// 	}
	// } else {
	// 	// 1. 下载zpkInfo.HelmUrl tgz文件
	// 	if zpkInfo.Data.HelmUrl == "" {
	// 		slog.Error("HelmUrl为空", "zpkInfo", zpkInfo)
	// 		return errors.New("HelmUrl为空")
	// 	}
	// 	//file:///Storage/202601/479d272753da0495156a8e5c1b12d2b6.zip
	// 	//zpkInfo.Data.Manifest.Web.ZipUR clear file://Storage
	// 	webZipPathClear := strings.Replace(zpkInfo.Data.Manifest.Web.ZipURL, "file:///Storage/", "", 1)
	// 	// webZipPathClear = "" + webZipPathClear
	// 	// 2.读取tgz文件中 files目录中的zip文件 zip文件地址是 files/{zpkInfo.Manifest.Web.ZipURL}
	// 	webZipPath := fmt.Sprintf(zpkInfo.Data.Manifest.Application.Identifie+"/files/Storage/%s", webZipPathClear)
	// 	zipData, err := helper.ExtractSingleFileFromTgz(zpkInfo.Data.HelmUrl, webZipPath)
	// 	if err != nil {
	// 		slog.Error("从tgz提取zip文件失败", "error", err, "helmUrl", zpkInfo.Data.HelmUrl, "zipPath", webZipPath)
	// 		return err
	// 	}

	// 	// 创建临时目录保存zip文件
	// 	tempDir := "/tmp/static-temp"
	// 	if err := os.MkdirAll(tempDir, os.ModePerm); err != nil {
	// 		slog.Error("创建临时目录失败", "error", err)
	// 		return err
	// 	}

	// 	tempZipPath := fmt.Sprintf("%s/%s", tempDir, filepath.Base(zpkInfo.Data.Manifest.Web.ZipURL))
	// 	if err := os.WriteFile(tempZipPath, zipData, 0644); err != nil {
	// 		slog.Error("保存zip文件失败", "error", err)
	// 		return err
	// 	}

	// 	// 3. 解压zip文件到microappPath目录中
	// 	microappPath := os.Getenv("MICROAPP_PATH")
	// 	if err := os.MkdirAll(microappPath, os.ModePerm); err != nil {
	// 		slog.Error("创建目标目录失败", "error", err)
	// 		return err
	// 	}

	// 	targetPath := fmt.Sprintf("%s/%s", microappPath, releaseName)
	// 	if err := os.MkdirAll(targetPath, os.ModePerm); err != nil {
	// 		slog.Error("创建应用目录失败", "error", err)
	// 		return err
	// 	}

	// 	// 解压zip文件
	// 	if err := extractZipToDir(tempZipPath, targetPath); err != nil {
	// 		slog.Error("解压zip文件失败", "error", err)
	// 		return err
	// 	}

	// 	// 清理临时文件
	// 	if err := os.RemoveAll(tempDir); err != nil {
	// 		slog.Error("清理临时文件失败", "error", err)
	// 		return err
	// 	}

	// 	slog.Info("静态资源下载成功", "releaseName", releaseName, "targetPath", targetPath)
	// }

	// return nil
}

// extractZipToDir 解压zip文件到指定目录
func extractZipToDir(zipPath, destDir string) error {
	// 打开zip文件
	zipReader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zipReader.Close()

	// 遍历zip文件中的每个文件
	for _, file := range zipReader.File {
		// 构造文件在目标目录中的路径
		filePath, err := secureZipPath(destDir, file.Name)
		if err != nil {
			return err
		}

		// 如果是目录，创建目录
		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(filePath, os.ModePerm); err != nil {
				return err
			}
			continue
		}

		// 确保文件的父目录存在
		if err := os.MkdirAll(filepath.Dir(filePath), os.ModePerm); err != nil {
			return err
		}

		// 打开zip中的文件
		fileInArchive, err := file.Open()
		if err != nil {
			return err
		}
		defer fileInArchive.Close()

		// 创建目标文件
		dstFile, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, file.Mode())
		if err != nil {
			return err
		}
		defer dstFile.Close()

		// 复制文件内容
		if _, err := io.Copy(dstFile, fileInArchive); err != nil {
			return err
		}
	}

	return nil
}

// secureZipPath rejects entries that would escape destDir after path cleaning.
func secureZipPath(destDir, name string) (string, error) {
	base := filepath.Clean(destDir)
	target := filepath.Join(base, name)
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("zip entry escapes destination: %q", name)
	}
	return target, nil
}

func downStaticMap(webzipUrl, frontendVersions map[string]string, releaseName, microappPath, parentVersion string) error {
	if len(webzipUrl) > 0 {
		// 下载静态资源包
		for k, url := range webzipUrl {
			// os.Stat(microappPath + "/" + k)
			kName := strings.ReplaceAll(k, "_", "-")
			version := strings.TrimSpace(frontendVersions[kName])
			if version == "" {
				version = parentVersion
			}
			if code := downAndUnzip(k, version, microappPath, releaseName, url); code != 0 {
				return fmt.Errorf("下载前端包失败: identifie=%s, version=%s, code=%d", kName, version, code)
			}
		}
		if err := writeCompleteMarker(microappPath, releaseName); err != nil {
			helper.Set(staticDownloadCacheKey+releaseName, NO_DOWN, time.Hour*24)
			return fmt.Errorf("mark microapp release cache complete: %w", err)
		}
	}
	return nil
}

func downAndUnzip(k string, version string, microappPath string, releaseName string, url string) int {
	kName := strings.ReplaceAll(k, "_", "-")

	// 生成锁 key，使用 releaseName+version+k 作为唯一标识
	lockKey := fmt.Sprintf("%s-%s", version, kName)

	// 如果正在下载中，跳过
	cacheKey := staticDownloadCacheKey + kName + "" + version
	cacheKeyOld := staticDownloadCacheKey + releaseName
	// if val, ok := helper.Get(cacheKey); ok && val.(string) == DOWNLOADING {
	// 	slog.Debug("资源正在下载中，跳过", "releaseName", releaseName, "version", version, "k", k)
	// 	return 0
	// }

	helper.Set(cacheKey, DOWNLOADING, time.Hour*24)
	helper.Set(cacheKeyOld, DOWNLOADING, time.Hour*24)

	// 获取并发锁
	mu := getDownloadMutex(lockKey)
	mu.Lock()
	defer mu.Unlock()
	defer releaseDownloadMutex(lockKey)
	if hasStaticFrontendEntry(staticFrontendCacheDir(microappPath, kName, version)) && hasCompleteMarker(microappPath, releaseName) {
		helper.Set(cacheKey, DOWNLOAD_SUCCESS, time.Hour*24)
		helper.Set(cacheKeyOld, DOWNLOAD_SUCCESS, time.Hour*24)
		return 0
	}

	err := os.MkdirAll(filepath.Join(microappPath, releaseName), os.ModePerm)
	if err != nil {
		slog.Error("创建目录失败", "error", err)
		helper.Set(cacheKey, NO_DOWN, time.Hour*24)
		helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
		return 1
	}
	if version != "" {
		err = os.MkdirAll(filepath.Join(microappPath, kName, version), os.ModePerm)
		if err != nil {
			slog.Error("创建目录失败", "error", err)
			helper.Set(cacheKey, NO_DOWN, time.Hour*24)
			helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
			return 1
		}
	}

	// 下载 zip 到临时文件（使用唯一文件名）
	tempZipFile := filepath.Join(os.TempDir(), fmt.Sprintf("%s-%s-%s-%s.zip", releaseName, k, version, helper.RandomString(12)))
	err = downloadZipFile(url, tempZipFile)
	if err != nil {
		slog.Error("下载静态资源包失败", "error", err, "url", url, "tempFile", tempZipFile)
		helper.Set(cacheKey, NO_DOWN, time.Hour*24)
		helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
		return 1
	}

	// 验证 zip 文件有效性
	zipReader, err := zip.OpenReader(tempZipFile)
	if err != nil {
		slog.Error("zip 文件验证失败", "error", err, "tempFile", tempZipFile)
		os.Remove(tempZipFile)
		helper.Set(cacheKey, NO_DOWN, time.Hour*24)
		helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
		return 2
	}
	zipReader.Close()

	// 解压到 releaseName 目录
	err = extractZipToDir(tempZipFile, microappPath+"/"+releaseName)
	if err != nil {
		slog.Error("解压静态资源包失败", "error", err, "tempFile", tempZipFile)
		os.Remove(tempZipFile)
		helper.Set(cacheKey, NO_DOWN, time.Hour*24)
		helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
		return 3
	}
	if version != "" {
		err = extractZipToDir(tempZipFile, microappPath+"/"+kName+"/"+version)
		if err != nil {
			slog.Error("解压静态资源包失败", "error", err, "tempFile", tempZipFile)
			os.Remove(tempZipFile)
			helper.Set(cacheKey, NO_DOWN, time.Hour*24)
			helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
			return 4
		}
	}

	// 清理临时 zip 文件
	os.Remove(tempZipFile)
	if version != "" {
		if err := writeCompleteMarker(microappPath, kName, version); err != nil {
			slog.Error("标记静态资源缓存完成失败", "error", err)
			helper.Set(cacheKey, NO_DOWN, time.Hour*24)
			helper.Set(cacheKeyOld, NO_DOWN, time.Hour*24)
			return 5
		}
	}
	helper.Set(cacheKey, DOWNLOAD_SUCCESS, time.Hour*24)
	helper.Set(cacheKeyOld, DOWNLOAD_SUCCESS, time.Hour*24)
	return 0
}

// downloadZipFile 下载 zip 文件到指定路径（不解压）
func downloadZipFile(url string, zipfile string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	zipFile, err := os.Create(zipfile)
	if err != nil {
		return err
	}
	defer zipFile.Close()

	_, err = io.Copy(zipFile, resp.Body)
	if err != nil {
		return err
	}

	// 确保文件内容完全写入磁盘
	return zipFile.Sync()
}
