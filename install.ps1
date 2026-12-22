# Installs geminipc, and cloudflared if it is missing, in a folder that is on the PATH.
& {
    $ErrorActionPreference = 'Stop'
    $folder = "$env:LOCALAPPDATA\Microsoft\WindowsApps"
    $release = 'https://github.com/geek0609/geminipc/releases/latest/download'
    function Save-Program($name, $url, $hash) {
        Write-Host "Downloading $name"
        curl.exe -fL --connect-timeout 30 --max-time 600 --progress-bar --create-dirs -o "$folder\$name.new" $url
        if ($LASTEXITCODE) { throw "Could not download $name." }
        if ($hash -and (Get-FileHash -Algorithm SHA256 "$folder\$name.new").Hash -ne $hash) {
            Remove-Item "$folder\$name.new"
            throw "$name does not match its checksum. Try again."
        }
        try { Move-Item -Force "$folder\$name.new" "$folder\$name.exe" }
        catch { throw "Could not replace $name. If it is running, close it and try again." }
    }
    $file = 'geminipc-windows-amd64.exe'
    $line = curl.exe -fsSL --connect-timeout 30 --max-time 60 "$release/checksums.txt" | Where-Object { $_ -match "^[0-9a-f]{64} [ *]$([regex]::Escape($file))$" }
    if ($LASTEXITCODE -or -not $line) { throw 'Could not download the checksum of geminipc.' }
    Save-Program geminipc "$release/$file" ($line -split ' ')[0]
    if (-not (Get-Command cloudflared -ErrorAction SilentlyContinue)) {
        Save-Program cloudflared https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe
    }
    Write-Host 'Installed. To start, run: geminipc'
}
