# Installs geminipc, and cloudflared if it is missing, in a folder that is on the PATH.
& {
    $ErrorActionPreference = 'Stop'
    $folder = "$env:LOCALAPPDATA\Microsoft\WindowsApps"
    function Save-Program($name, $url) {
        Write-Host "Downloading $name"
        curl.exe -fL --progress-bar --create-dirs -o "$folder\$name.new" $url
        if ($LASTEXITCODE) { throw "Could not download $name." }
        try { Move-Item -Force "$folder\$name.new" "$folder\$name.exe" }
        catch { throw "Could not replace $name. If it is running, close it and try again." }
    }
    Save-Program geminipc https://github.com/geek0609/geminipc/releases/latest/download/geminipc-windows-amd64.exe
    if (-not (Get-Command cloudflared -ErrorAction SilentlyContinue)) {
        Save-Program cloudflared https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe
    }
    Write-Host 'Installed. To start, run: geminipc'
}
