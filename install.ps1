# Install hoist from its GitHub releases on Windows.
#
#   irm https://raw.githubusercontent.com/Rasalas/hoist/main/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/Rasalas/hoist/main/install.ps1))) -Version 0.3.1
#
# Downloads the zip for this system, checks it against the release's
# checksums.txt, puts hoist.exe into %LOCALAPPDATA%\Programs\hoist (or -Dir)
# and adds that folder to the user PATH. Needs no administrator rights.
# With irm | iex, $env:HOIST_VERSION and $env:HOIST_INSTALL_DIR stand in for the parameters.

param(
    [string]$Version = $env:HOIST_VERSION,
    [string]$Dir = $env:HOIST_INSTALL_DIR
)

function Install-Hoist {
    param([string]$Version, [string]$Dir)
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is slow with the progress bar
    $repo = 'Rasalas/hoist'
    # Overrides for tests, not for normal use.
    $api = if ($env:HOIST_INSTALL_API) { $env:HOIST_INSTALL_API } else { "https://api.github.com/repos/$repo" }
    $download = if ($env:HOIST_INSTALL_DOWNLOAD) { $env:HOIST_INSTALL_DOWNLOAD } else { "https://github.com/$repo/releases/download" }
    if (-not $Dir) { $Dir = Join-Path $env:LOCALAPPDATA 'Programs\hoist' }

    # Windows PowerShell 5.1 may still default to TLS 1.0.
    if ($PSVersionTable.PSVersion.Major -lt 6) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }

    $arch = $null
    try { $arch = [string][System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch { }
    if (-not $arch) { $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }
    switch -Regex ($arch) {
        '^(X64|AMD64)$' { $arch = 'amd64' }
        '^(Arm64|ARM64)$' { $arch = 'arm64' }
        default { throw "No hoist release for this processor ($arch); build it with: go install github.com/rasalas/hoist@latest" }
    }

    $Version = "$Version".TrimStart('v')
    if (-not $Version) {
        try {
            $latest = Invoke-RestMethod -UseBasicParsing -Headers @{ Accept = 'application/vnd.github+json' } -Uri "$api/releases/latest"
        } catch {
            $body = "$($_.ErrorDetails.Message) $($_.Exception.Message)"
            if ($body -match 'rate limit') {
                throw "GitHub's API rate limit for your network is used up (unauthenticated requests are limited per hour). Try again later, or name the release: `$env:HOIST_VERSION = 'X.Y.Z' (see https://github.com/$repo/releases)"
            }
            throw "Could not ask GitHub for the latest release: $($_.Exception.Message)"
        }
        if ("$($latest.message)" -match 'rate limit') {
            throw "GitHub's API rate limit for your network is used up. Try again later, or set `$env:HOIST_VERSION = 'X.Y.Z'"
        }
        $Version = "$($latest.tag_name)".TrimStart('v')
        if (-not $Version) { throw "No release found at https://github.com/$repo/releases" }
    }

    $archive = "hoist_${Version}_windows_$arch.zip"
    Write-Host "Installing hoist $Version (windows/$arch) into $Dir"

    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("hoist-install-" + [guid]::NewGuid())
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $sums = Join-Path $tmp 'checksums.txt'
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$download/v$Version/checksums.txt" -OutFile $sums
        } catch {
            throw "Release v$Version not found (checksums.txt: $($_.Exception.Message))"
        }
        $want = $null
        foreach ($line in Get-Content $sums) {
            $f = -split $line
            if ($f.Count -eq 2 -and $f[1].TrimStart('*') -eq $archive) { $want = $f[0].ToLowerInvariant() }
        }
        if (-not $want) { throw "Release v$Version has no $archive" }

        $zip = Join-Path $tmp $archive
        Invoke-WebRequest -UseBasicParsing -Uri "$download/v$Version/$archive" -OutFile $zip
        $got = (Get-FileHash -Algorithm SHA256 -Path $zip).Hash.ToLowerInvariant()
        if ($got -ne $want) { throw "$archive does not match its checksum in checksums.txt; nothing was installed" }

        $x = Join-Path $tmp 'x'
        Expand-Archive -Path $zip -DestinationPath $x
        $exe = Join-Path $x 'hoist.exe'
        if (-not (Test-Path $exe)) { throw "$archive holds no hoist.exe" }

        New-Item -ItemType Directory -Force -Path $Dir | Out-Null
        $target = Join-Path $Dir 'hoist.exe'
        # A running hoist.exe cannot be overwritten, but it can be renamed; hoist removes .old on its next start.
        if (Test-Path $target) {
            Remove-Item -Force -ErrorAction SilentlyContinue "$target.old"
            Move-Item -Force $target "$target.old"
        }
        Move-Item -Force $exe $target
    } finally {
        Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tmp
    }
    Write-Host "Installed hoist $Version at $target"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $parts = @("$userPath" -split ';' | Where-Object { $_ })
    if ($parts -notcontains $Dir) {
        [Environment]::SetEnvironmentVariable('Path', (($parts + $Dir) -join ';'), 'User')
        Write-Host "Added $Dir to your user PATH; open a new terminal to use hoist there."
    }
    if (@($env:Path -split ';') -notcontains $Dir) { $env:Path = "$env:Path;$Dir" }
}

Install-Hoist -Version $Version -Dir $Dir
