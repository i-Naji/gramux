# Installs the newest Gramux for Windows, or updates it:
#
#   irm https://raw.githubusercontent.com/i-Naji/gramux/main/install.ps1 | iex
#
# It downloads the release from GitHub, checks its SHA-256, puts gramux.exe in
# %LOCALAPPDATA%\Programs\gramux and adds that folder to your PATH. It needs no
# administrator. $env:GRAMUX_INSTALL_DIR names another folder, $env:GRAMUX_VERSION
# another version, such as 0.2.0.

function Install-Gramux {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # drawing it makes downloads slow
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $repo = 'https://github.com/i-Naji/gramux/releases'
    $dir = $env:GRAMUX_INSTALL_DIR
    if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\gramux' }

    # What Windows itself is, also when this shell is emulated.
    $cpu = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').PROCESSOR_ARCHITECTURE
    switch ($cpu) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { throw "Gramux was not installed: there is no release for $cpu" }
    }

    $version = $env:GRAMUX_VERSION
    if (-not $version) {
        # The address of the newest release ends in its version.
        $ask = [Net.WebRequest]::Create("$repo/latest")
        $ask.AllowAutoRedirect = $false
        $answer = $ask.GetResponse()
        $version = ($answer.Headers['Location'] -split '/')[-1]
        $answer.Close()
    }
    $version = $version -replace '^v', ''
    if ($version -notmatch '^\d+\.\d+\.\d+') { throw "Gramux was not installed: '$version' is not a version" }

    $archive = "gramux_${version}_windows_$arch.zip"
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('gramux-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory $tmp | Out-Null
    try {
        Write-Host "Downloading Gramux $version for windows/$arch"
        Invoke-WebRequest -UseBasicParsing "$repo/download/v$version/$archive" -OutFile "$tmp\$archive"
        Invoke-WebRequest -UseBasicParsing "$repo/download/v$version/checksums.txt" -OutFile "$tmp\checksums.txt"
        $want = Get-Content "$tmp\checksums.txt" | ForEach-Object { $hash, $name = $_ -split '\s+', 2; if ($name -eq $archive) { $hash } }
        $got = (Get-FileHash -Algorithm SHA256 "$tmp\$archive").Hash
        if (-not $want -or $want -ne $got) { throw "Gramux was not installed: the checksum of $archive is wrong" }

        Expand-Archive "$tmp\$archive" "$tmp\out"
        New-Item -ItemType Directory -Force $dir | Out-Null
        $exe = Join-Path $dir 'gramux.exe'
        # Windows does not replace a program that runs, but lets it be renamed.
        Get-ChildItem $dir -Filter 'gramux.exe.old-*' | Remove-Item -Force -ErrorAction SilentlyContinue
        $old = $null
        if (Test-Path $exe) {
            $old = "$exe.old-" + [guid]::NewGuid().ToString('N').Substring(0, 8)
            Move-Item $exe $old
        }
        try { Copy-Item "$tmp\out\gramux.exe" $exe }
        catch {
            if ($old) { Move-Item -Force $old $exe }
            throw
        }
        if ($old) { Remove-Item -Force $old -ErrorAction SilentlyContinue }
    }
    finally { Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue }
    Write-Host "Installed $(& $exe version) in $dir"

    # Read and written as it is, so entries such as %USERPROFILE%\bin stay so.
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    $path = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
    $entries = $path -split ';' | Where-Object { $_ }
    if (-not ($entries | Where-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') -eq $dir.TrimEnd('\') })) {
        $key.SetValue('Path', (@($entries) + $dir) -join ';', 'ExpandString')
        # Setting any variable this way tells open programs to look again.
        [Environment]::SetEnvironmentVariable('GRAMUX_INSTALLING', $null, 'User')
        Write-Host "Added $dir to your PATH. Other terminals that are open need to be opened again."
    }
    $key.Close()
    if (-not (($env:Path -split ';') -contains $dir)) { $env:Path = "$env:Path;$dir" }
    $found = (Get-Command gramux -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source
    if ($found -and $found -ne $exe) { Write-Host "But your shell runs another copy, $found. Remove that one." }
    Write-Host 'Next: gramux demo to try it, or gramux setup. After an update: gramux service restart.'
}

Install-Gramux
