# 构建 shelldeck-go（使用 g 安装的 Go 1.27.5）
$env:GOROOT = "$HOME\.g\go"
$env:Path = -join("$HOME\.g\bin;", "$env:GOROOT\bin;", "$env:Path")
$env:GOPROXY = "https://goproxy.cn,direct"

Write-Host "正在构建 shelldeck.exe ..." -ForegroundColor Cyan
go build -o shelldeck.exe .
if ($LASTEXITCODE -ne 0) {
  Write-Host "构建失败" -ForegroundColor Red
  exit $LASTEXITCODE
}
Write-Host "构建完成：$PWD\shelldeck.exe" -ForegroundColor Green
