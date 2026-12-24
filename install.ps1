# Installs geminipc in a folder that is on the PATH, and cloudflared if it is missing. Run it again to update both.
# $env:GEMINIPC_VERSION = 'v1.2.3' installs that version instead of the newest one.
& {
    $ErrorActionPreference = 'Stop'
    $folder = "$env:LOCALAPPDATA\Microsoft\WindowsApps"
    $release = 'https://github.com/geek0609/geminipc/releases/latest/download'
    if ($env:GEMINIPC_VERSION) { $release = "https://github.com/geek0609/geminipc/releases/download/$env:GEMINIPC_VERSION" }
    function Save-Program($name, $url, $hash) {
        $program = "$folder\$name.exe"
        $new = "$folder\$name.new"
        Write-Host "Downloading $name"
        curl.exe -fL --connect-timeout 30 --max-time 600 --progress-bar --create-dirs -o $new $url
        if ($LASTEXITCODE) {
            Remove-Item $new -ErrorAction SilentlyContinue
            throw "Could not download $name. Try again."
        }
        if ($hash -and (Get-FileHash -Algorithm SHA256 $new).Hash -ne $hash) {
            Remove-Item $new
            throw "$name does not match its checksum. Try again."
        }
        # A running program can't be replaced, but it can be renamed. geminipc knows these names and deletes the files when it starts.
        $old = $null
        foreach ($to in "$program.old", "$program.old2", "$program.old3", "$program.old4", "$program.old5") {
            if (-not (Test-Path $program)) { break }
            try { [IO.File]::Delete($to); [IO.File]::Move($program, $to); $old = $to } catch { }
        }
        try { [IO.File]::Move($new, $program) }
        catch {
            if ($old) { [IO.File]::Move($old, $program) }
            Remove-Item $new -ErrorAction SilentlyContinue
            throw "Could not replace $name. Close geminipc and try again."
        }
        if ($old) { try { [IO.File]::Delete($old) } catch { } }
    }
    $file = 'geminipc-windows-amd64.exe'
    $line = curl.exe -fsSL --connect-timeout 30 --max-time 60 "$release/checksums.txt" | Where-Object { $_ -match "^[0-9a-f]{64} [ *]$([regex]::Escape($file))$" }
    if ($LASTEXITCODE -or -not $line) { throw 'Could not download the checksum of geminipc. Try again.' }
    Save-Program geminipc "$release/$file" ($line -split ' ')[0]
    # a copy anywhere else belongs to the user or a package manager
    $ours = Test-Path "$folder\cloudflared.exe"
    if ($ours -or -not (Get-Command cloudflared -ErrorAction SilentlyContinue)) {
        $file = 'cloudflared-windows-amd64.exe'
        $url = "https://github.com/cloudflare/cloudflared/releases/latest/download/$file"
        # GitHub's own digest of the file. GitHub allows 60 requests an hour from one address, so it may not answer.
        $hash = $null
        try {
            $latest = curl.exe -fsL --connect-timeout 30 --max-time 60 https://api.github.com/repos/cloudflare/cloudflared/releases/latest | Out-String | ConvertFrom-Json
            $digest = ($latest.assets | Where-Object { $_.name -eq $file }).digest
            if ($digest -match '^sha256:([0-9a-f]{64})$') {
                $hash = $Matches[1]
                $url = "https://github.com/cloudflare/cloudflared/releases/download/$($latest.tag_name)/$file"
            }
        } catch { }
        if ($ours -and -not $hash) {
            Write-Host 'Kept your cloudflared, because GitHub did not say which version is the newest.'
        } elseif ($ours -and (Get-FileHash -Algorithm SHA256 "$folder\cloudflared.exe").Hash -eq $hash) {
            Write-Host 'cloudflared is up to date'
        } else {
            if (-not $hash) { Write-Host 'GitHub did not give the checksum of cloudflared, so the download is not checked.' }
            try { Save-Program cloudflared $url $hash }
            catch {
                if (-not $ours) { throw "geminipc is installed, but it also needs cloudflared. $_" }
                Write-Host "Kept your cloudflared. $_"
            }
        }
    }
    if (Test-Path "$folder\geminipc.exe.old*") { Write-Host 'Installed. If geminipc is open, close it. Then run: geminipc' }
    else { Write-Host 'Installed. To start, run: geminipc' }
}
