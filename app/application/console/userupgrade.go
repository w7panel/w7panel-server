package console

import (
	"context"
	"encoding/json"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"github.com/w7panel/w7panel/common/service/k8s"
	userservice "github.com/w7panel/w7panel/common/service/user"
	console2 "github.com/we7coreteam/w7-rangine-go/v2/src/console"
)

type UserUpgrade struct {
	console2.Abstract
}

func (c UserUpgrade) GetName() string {
	return "user-upgrade"
}

func (c UserUpgrade) Configure(cmd *cobra.Command) {
	cmd.Flags().Bool("dry-run", false, "仅预览用户格式迁移，不写入集群")
	cmd.Flags().String("backup-dir", "runtime/user-migration", "迁移前用户备份目录（包含凭据）")
}

func (c UserUpgrade) GetDescription() string {
	return "升级用户到 base/cloud/oidc 格式并保留已有 namespace"
}

func (c UserUpgrade) Handle(cmd *cobra.Command, args []string) {
	sdk := k8s.NewK8sClient().Sdk
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	if dryRun {
		if err := userservice.PreviewUserMigration(context.Background(), sdk); err != nil {
			slog.Error("预览用户迁移失败", "error", err)
			os.Exit(1)
		}
		return
	}
	backupDir, _ := cmd.Flags().GetString("backup-dir")
	users, err := sdk.DynamicClient().Resource(userservice.GVR).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		slog.Error("备份用户读取失败", "error", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		slog.Error("创建备份目录失败", "error", err)
		os.Exit(1)
	}
	data, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		slog.Error("序列化备份失败", "error", err)
		os.Exit(1)
	}
	file, err := os.OpenFile(filepath.Join(backupDir, "users-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		slog.Error("创建用户备份失败", "error", err)
		os.Exit(1)
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		slog.Error("写入用户备份失败", "error", err, "closeError", closeErr)
		os.Exit(1)
	}
	if err := userservice.MigrateServiceAccounts(context.Background(), sdk); err != nil {
		slog.Error("升级用户失败", "error", err)
		os.Exit(1)
	}
	if err := userservice.MigrateUserFormat(context.Background(), sdk); err != nil {
		slog.Error("迁移用户格式失败", "error", err)
		os.Exit(1)
	}
	slog.Info("升级用户完成")
}
