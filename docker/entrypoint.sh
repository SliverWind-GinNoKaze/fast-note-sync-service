#!/bin/sh

# 检查环境变量
if [ -z "$P_NAME" ] || [ -z "$P_BIN" ]; then
    echo "Error: P_NAME or P_BIN not set"
    exit 1
fi

# 切换目录
cd "/${P_NAME}/" || { echo "Failed to cd to /${P_NAME}/"; exit 1; }

# 创建日志目录
mkdir -p storage/logs || { echo "Failed to create logs dir"; exit 1; }

# 使用 exec 直接拉起 Go 进程作为 PID 1，确保 docker stop/restart 的 SIGTERM 直接送达服务端完成优雅停机
exec "/${P_NAME}/${P_BIN}" run "$@"
