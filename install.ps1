# Installs geminipc in a folder that is on the PATH, and cloudflared if it is missing. Run it again to update both.
# $env:GEMINIPC_VERSION = 'v1.2.3' installs that version instead of the newest one.
& {
    $ErrorActionPreference = 'Stop'
    $folder = "$env:LOCALAPPDATA\Microsoft\WindowsApps"
    $release = 'https://github.com/geek0609/geminipc/releases/latest/download'
    if ($env:GEMINIPC_VERSION) { $release = "https://github.com/geek0609/geminipc/releases/download/$env:GEMINIPC_VERSION" }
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
    # a copy anywhere else belongs to the user or a package manager
    $ours = Test-Path "$folder\cloudflared.exe"
    if ($ours -or -not (Get-Command cloudflared -ErrorAction SilentlyContinue)) {
        $file = 'cloudflared-windows-amd64.exe'
        # GitHub's own digest of the file. GitHub allows 60 requests an hour from one address, so it may not answer.
        $hash = $null
        try {
            $latest = curl.exe -fsL --connect-timeout 30 --max-time 60 https://api.github.com/repos/cloudflare/cloudflared/releases/latest | Out-String | ConvertFrom-Json
            $digest = ($latest.assets | Where-Object { $_.name -eq $file }).digest
            if ($digest -match '^sha256:([0-9a-f]{64})$') { $hash = $Matches[1] }
        } catch { }
        if ($hash) {
            if ($ours -and (Get-FileHash -Algorithm SHA256 "$folder\cloudflared.exe").Hash -eq $hash) { Write-Host 'cloudflared is up to date' }
            else { Save-Program cloudflared "https://github.com/cloudflare/cloudflared/releases/download/$($latest.tag_name)/$file" $hash }
        } elseif ($ours) {
            Write-Host 'Did not update cloudflared, because GitHub did not give its checksum. To update it, run this again in an hour.'
        } else {
            Write-Host "The checksum of cloudflared can't be checked now, because GitHub did not give it. To check it, run this again in an hour."
            Save-Program cloudflared "https://github.com/cloudflare/cloudflared/releases/latest/download/$file"
        }
    }
    Write-Host 'Installed. To start, run: geminipc'
}
