$ErrorActionPreference = "Stop"

$Repo = "Yash-K-Jagani/CellBox"
$InstallDir = if ($env:CELLBOX_BIN_DIR) { $env:CELLBOX_BIN_DIR } else { Join-Path $env:LOCALAPPDATA "CellBox\bin" }
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

if (Get-Command go -ErrorAction SilentlyContinue) {
    $Tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("cellbox-install-" + [guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Force -Path $Tmp | Out-Null
    try {
        git clone --depth 1 "https://github.com/$Repo.git" "$Tmp\CellBox"
        Push-Location "$Tmp\CellBox"
        $OutExe = Join-Path $InstallDir "cellbox.exe"
        go build -o $OutExe ./cmd/cellbox
        Write-Host "Installed cellbox.exe to $OutExe"
    } finally {
        Pop-Location -ErrorAction SilentlyContinue
        Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $Tmp
    }
} else {
    Write-Error "Go toolchain not found. Install Go 1.22+ or download a release from https://github.com/$Repo/releases"
}
