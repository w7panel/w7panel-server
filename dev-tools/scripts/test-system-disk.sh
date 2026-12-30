#!/bin/sh
# 仅用容器内临时数据检查 Agent 统计命令，不访问集群或挂载宿主机目录。
set -eu
cd "$(dirname "$0")/../.."
docker run --rm --network none --tmpfs /volume:rw --tmpfs /volume/nested:rw -i ubuntu:24.04 sh -eu -c '
script=$(cat)
measure() { timeout -k 1 7 /usr/bin/perl -e "$script" -- "$@"; }
reject() {
    if measure "$@" >/dev/null 2>&1; then
        echo "unexpected success $*" >&2
        exit 1
    fi
}
root=/volume
mounted=/proc/1/root/volume
dir=system-rootfs/app-id/desktop-kde/system
mkdir -p "$root/$dir" "$root/website" "$root/other" "$root/nested/system" /unmounted/system
dd if=/dev/zero of="$root/$dir/data" bs=1024 count=256 status=none
dd if=/dev/zero of="$root/website/data" bs=1024 count=1024 status=none
ln "$root/$dir/data" "$root/other/link"
ln -s "$root/website" "$root/link"
ln -s "$root" "$root/redirect"
ln -s "$root/website" "$root/$dir/ignore"
single=$(du -sx -B1 "$root/$dir" | cut -f1)
both=$(du -sxc -B1 "$root/$dir" "$root/other" | tail -1 | cut -f1)
test "$(measure "$root" "$dir" | tail -1 | cut -f1)" = "$single"
test "$(measure "$mounted" "$dir" other | tail -1 | cut -f1)" = "$both"
test "$single" -lt "$(du -sx -B1 "$root" | cut -f1)"
# 注解指向 upper 时，只统计该 PVC 子目录，排除同级 work 和镜像文件。
mkdir -p "$root/overlay/upper" "$root/overlay/work" "$root/overlay/lower"
dd if=/dev/zero of="$root/overlay/upper/changed" bs=1024 count=64 status=none
dd if=/dev/zero of="$root/overlay/work/temp" bs=1024 count=32 status=none
dd if=/dev/zero of="$root/overlay/lower/image" bs=1024 count=512 status=none
upper=$(du -sx -B1 "$root/overlay/upper" | cut -f1)
test "$(measure "$mounted" overlay/upper | tail -1 | cut -f1)" = "$upper"
test "$upper" -lt "$(measure "$mounted" overlay | tail -1 | cut -f1)"
reject "$root" "$dir" missing
reject "$root" ""
reject "$root" link
reject "$root" redirect/website
reject "$root" "$dir/data"
reject "$root" ../volume/website
reject "$root" /website
reject "$root" nested/system
reject /proc/1/root/unmounted system
echo "system directory $single bytes, with second directory $both bytes, all checks passed"
' < common/service/k8s/appgroup/system_disk.pl
