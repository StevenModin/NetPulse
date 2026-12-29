$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

try {
    # Generate a COFF resource object so Explorer sees the icon on the EXE.
    go run ./tools/winicon icon.ico mygo_windows_amd64.syso
    if ($LASTEXITCODE -ne 0) {
        throw "icon resource generation failed with exit code $LASTEXITCODE"
    }

    # icon.png and tray.png are embedded by main.go for the window and system tray.
    go build -tags mygo_nowebview -ldflags '-s -w -H windowsgui' -o NetPulse.exe .
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed with exit code $LASTEXITCODE"
    }
}
finally {
    Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $PSScriptRoot 'mygo_windows_amd64.syso')
}
