# Teamup installer for Windows PowerShell 5.1.
# irm https://github.com/4piu/agent-teamup/releases/latest/download/install.ps1 | iex

& {
    # Capture the original spellings before PowerShell's advanced parameter
    # binder abbreviates parameter names or emits its own diagnostics.
    $arguments = @{}
    $problem = $null
    for ($index = 0; $index -lt $args.Count; $index++) {
        $name = [string]$args[$index]
        $attached = $name.EndsWith(':')
        if ($attached) { $name = $name.Substring(0, $name.Length - 1) }
        if ($name -eq '-Yes') {
            if (!$attached) {
                $arguments.Yes = $true
            } elseif ($args[$index + 1] -is [bool]) {
                $index++
                $arguments.Yes = $args[$index]
            } else {
                $problem = 'unknown parameter -Yes:'
                break
            }
            continue
        }
        switch ($name) {
            '-Channel' { $key = 'Channel' }
            '-Plugins' { $key = 'Plugins' }
            '-Dir' { $key = 'Dir' }
            default { $problem = "unknown parameter $name"; break }
        }
        if ($problem) { break }
        if ($arguments.ContainsKey($key)) {
            $problem = "$name may only be specified once"
            break
        }
        $index++
        $value = $args[$index]
        if ($null -eq $value -or $value -eq '' -or ($value -is [string] -and $value.StartsWith('-'))) {
            switch ($key) {
                'Channel' { $problem = '-Channel must be stable or dev' }
                'Plugins' { $problem = "-Plugins takes webui, agents or none, not ''" }
                'Dir' { $problem = '-Dir needs a value' }
            }
            break
        }
        $arguments[$key] = $value
    }

    function Write-UsageError([string]$Message) {
        [Console]::Error.WriteLine("install.ps1: $Message")
        [Console]::Error.WriteLine('usage: install.ps1 [-Channel stable|dev] [-Plugins LIST|none] [-Dir DIR] [-Yes]')
        $global:LASTEXITCODE = 2
    }

    if ($problem) {
        Write-UsageError $problem
        return
    }

    & {
        [CmdletBinding(PositionalBinding = $false)]
        param([string]$Channel, [string[]]$Plugins, [string]$Dir, [switch]$Yes)

        $ErrorActionPreference = 'Stop'
        $tick = [char]0x2713
        $cross = [char]0x2717
        $dash = [char]0x2013
        $platform = 'windows_amd64'

        function Read-Choice([string]$Question, [string[]]$Choices) {
            do {
                Write-Host "$Question " -NoNewline
                $answer = ([string](Read-Host)).Trim().ToLowerInvariant()
            } until ($answer -eq '' -or $answer -in $Choices)
            return $answer
        }

        function Assert-UniqueJsonKeys($Element) {
            if ([string]$Element.Attribute('type').Value -eq 'object') {
                $keys = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
                foreach ($child in $Element.Elements()) {
                    $key = $child.Name.LocalName
                    if ($child.Name.NamespaceName -eq 'item') { $key = $child.Attribute('item').Value }
                    if (!$keys.Add($key)) { throw "duplicate JSON key `"$key`"" }
                }
            }
            foreach ($child in $Element.Elements()) { Assert-UniqueJsonKeys $child }
        }

        function Read-RecordedChannel([string]$Pin) {
            try {
                $file = Get-Item -LiteralPath $Pin -Force
                if ($file.PSIsContainer) { throw 'not a file' }
                if ($file.Length -gt 1048576) { throw 'toolchain exceeds size limit' }
                $bytes = [IO.File]::ReadAllBytes($file.FullName)
            } catch {
                if ($_.Exception.Message -eq 'toolchain exceeds size limit') { throw }
                throw "couldn't read the toolchain."
            }
            try {
                # The .NET JSON reader preserves the members of each object,
                # including duplicate names that ConvertFrom-Json would lose.
                Add-Type -AssemblyName System.Runtime.Serialization, System.Xml.Linq
                $reader = [Runtime.Serialization.Json.JsonReaderWriterFactory]::CreateJsonReader(
                    $bytes, [Xml.XmlDictionaryReaderQuotas]::Max)
                try {
                    $root = [Xml.Linq.XElement]::Load($reader)
                } finally {
                    $reader.Dispose()
                }
                if ($root.Attribute('type').Value -ne 'object') { throw 'not an object' }
            } catch {
                throw 'malformed toolchain JSON'
            }
            Assert-UniqueJsonKeys $root
            $fields = @($root.Elements() | Where-Object { $_.Name.LocalName -eq 'channel' })
            if ($fields.Count -eq 0) { return 'stable' }
            if ($fields.Count -gt 1) { throw 'duplicate JSON key "channel"' }
            $field = $fields[0]
            if ($field.Attribute('type').Value -eq 'string' -and $field.Value -cin @('stable', 'dev')) {
                return $field.Value
            }
            $value = $field.Value
            if ($field.Attribute('type').Value -eq 'null') { $value = 'null' }
            throw "unsupported channel $value"
        }

        function Save-Https([string]$Url, [string]$Destination, [string]$Failure) {
            try {
                $uri = [Uri]::new($Url, [UriKind]::Absolute)
                for ($redirects = 0; $redirects -le 10; $redirects++) {
                    if ($uri.Scheme -ne 'https') { throw 'HTTPS required' }
                    # Check the next URL before sending a request to it.
                    try {
                        $response = Invoke-WebRequest -Uri $uri -UseBasicParsing -MaximumRedirection 0 `
                            -UserAgent 'Teamup Installer' -TimeoutSec 900 -ErrorAction SilentlyContinue `
                            -ErrorVariable requestError
                    } catch {
                        $response = $_.Exception.Response
                        if ($null -eq $response) { throw }
                    }
                    if ($null -eq $response -and $requestError.Count -gt 0) {
                        $response = $requestError[0].Exception.Response
                    }
                    $status = [int]$response.StatusCode
                    if ($status -ge 200 -and $status -lt 300) {
                        $file = [IO.File]::Create($Destination)
                        try {
                            $response.RawContentStream.Position = 0
                            $response.RawContentStream.CopyTo($file)
                        } finally {
                            $file.Dispose()
                            $response.RawContentStream.Dispose()
                        }
                        return
                    }
                    if ($status -notin @(301, 302, 303, 307, 308)) { throw "HTTP $status" }
                    $location = [string]$response.Headers['Location']
                    if (!$location) { throw 'redirect is missing Location' }
                    $uri = [Uri]::new($uri, $location)
                }
            } catch {
                throw $Failure
            }
            throw $Failure
        }

        function Compare-Identifier([string]$Left, [string]$Right) {
            $leftNumber = $Left -cmatch '\A[0-9]+\z'
            $rightNumber = $Right -cmatch '\A[0-9]+\z'
            if ($leftNumber -and $rightNumber) {
                $Left = $Left.TrimStart('0')
                $Right = $Right.TrimStart('0')
                if ($Left.Length -ne $Right.Length) { return $Left.Length.CompareTo($Right.Length) }
                return [string]::CompareOrdinal($Left, $Right)
            }
            if ($leftNumber) { return -1 }
            if ($rightNumber) { return 1 }
            return [string]::CompareOrdinal($Left, $Right)
        }

        function Compare-Version([string]$Left, [string]$Right) {
            $a = $Left -split '-', 2
            $b = $Right -split '-', 2
            $aCore = $a[0].Split('.')
            $bCore = $b[0].Split('.')
            for ($part = 0; $part -lt 3; $part++) {
                $order = Compare-Identifier $aCore[$part] $bCore[$part]
                if ($order) { return $order }
            }
            if ($a.Count -eq 1 -or $b.Count -eq 1) { return $b.Count.CompareTo($a.Count) }
            $aPre = $a[1].Split('.')
            $bPre = $b[1].Split('.')
            for ($part = 0; $part -lt [Math]::Min($aPre.Count, $bPre.Count); $part++) {
                $order = Compare-Identifier $aPre[$part] $bPre[$part]
                if ($order) { return $order }
            }
            return $aPre.Count.CompareTo($bPre.Count)
        }

        function Find-Release([string]$ApiBase, [string]$ListFile) {
            $best = $null
            $number = '(?:0|[1-9][0-9]*)'
            $core = "$number\.$number\.$number"
            $devArchive = '\Ateamup_([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z][0-9A-Za-z.-]*)?)_' + $platform + '\.tar\.gz\z'
            for ($page = 1; $page -le 5; $page++) {
                Save-Https "${ApiBase}?per_page=100&page=$page" $ListFile "couldn't reach the release list."
                # Windows PowerShell writes the parsed array as a single object.
                $releases = ConvertFrom-Json -InputObject ([IO.File]::ReadAllText($ListFile))
                foreach ($release in $releases) {
                    if ($null -eq $release -or $release.draft) { continue }
                    $version = $null
                    if (!$release.prerelease -and $release.tag_name -cmatch "\Av($core)\z") {
                        $version = $Matches[1]
                    } elseif ($Channel -ceq 'dev' -and $release.tag_name -ceq 'dev') {
                        foreach ($asset in $release.assets) {
                            if ($asset.name -cmatch $devArchive) { $version = $Matches[1]; break }
                        }
                    }
                    if (!$version) { continue }
                    $archiveName = "teamup_${version}_$platform.tar.gz"
                    $archives = @($release.assets | Where-Object { $_.name -ceq $archiveName })
                    $checksums = @($release.assets | Where-Object { $_.name -ceq 'SHA256SUMS' })
                    if ($archives.Count -ne 1 -or $checksums.Count -ne 1 -or
                        !$archives[0].browser_download_url -or !$checksums[0].browser_download_url) { continue }
                    if ($null -eq $best -or (Compare-Version $version $best.Version) -gt 0) {
                        $best = @{
                            Version = $version
                            ArchiveName = $archiveName
                            ArchiveUrl = $archives[0].browser_download_url
                            ChecksumUrl = $checksums[0].browser_download_url
                        }
                    }
                }
                if ($releases.Count -lt 100) { break }
            }
            return $best
        }

        function Install-Launcher([string]$Unpacked, [string]$Bin) {
            $target = Join-Path $Bin 'teamup.exe'
            $old = Join-Path $Bin 'teamup.old.exe'
            try {
                $null = [IO.Directory]::CreateDirectory($Bin)
            } catch {
                throw "couldn't create $Bin."
            }
            $staged = Join-Path $Bin ('.teamup-' + [Guid]::NewGuid().ToString('N') + '.exe')
            try {
                [IO.File]::Copy($Unpacked, $staged)
                try {
                    [IO.File]::Delete($old)
                } catch [UnauthorizedAccessException], [IO.IOException] {
                    $code = $_.Exception.HResult -band 0xffff
                    if ($code -notin @(5, 32, 33) -or ![IO.File]::Exists($old)) { throw }
                    throw "An older teamup is still running from $old; close it (for example a teamup open window) and try again."
                }
                $hadTarget = [IO.File]::Exists($target)
                if ($hadTarget) { [IO.File]::Move($target, $old) }
                try {
                    [IO.File]::Move($staged, $target)
                } catch {
                    if ($hadTarget) { [IO.File]::Move($old, $target) }
                    throw
                }
            } finally {
                if ([IO.File]::Exists($staged)) { [IO.File]::Delete($staged) }
            }
        }

        function Test-PathEntry([string]$Value, [string]$Bin) {
            $wanted = $Bin.TrimEnd('\')
            foreach ($entry in $Value.Split(';')) {
                $expanded = [Environment]::ExpandEnvironmentVariables($entry).TrimEnd('\')
                if ([string]::Equals($expanded, $wanted, [StringComparison]::OrdinalIgnoreCase)) { return $true }
            }
            return $false
        }

        function Add-PathEntry([string]$Value, [string]$Bin) {
            if (!$Value) { return $Bin }
            return "$Value;$Bin"
        }

        function Add-UserPath([string]$Bin) {
            $environmentKey = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
            try {
                $userPath = [string]$environmentKey.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
                $changed = !(Test-PathEntry $userPath $Bin)
                if ($changed) {
                    $environmentKey.SetValue('Path', (Add-PathEntry $userPath $Bin), 'ExpandString')
                }
            } finally {
                $environmentKey.Dispose()
            }
            if ($changed) {
                if (!('Teamup.Installer.PathBroadcast' -as [type])) {
                    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
namespace Teamup.Installer {
    public static class PathBroadcast {
        [DllImport("user32.dll", EntryPoint = "SendMessageTimeoutW", CharSet = CharSet.Unicode, ExactSpelling = true)]
        public static extern IntPtr SendMessageTimeout(IntPtr window, uint message,
            UIntPtr wParam, string lParam, uint flags, uint timeout, out UIntPtr result);
    }
}
'@
                }
                $result = [UIntPtr]::Zero
                $null = [Teamup.Installer.PathBroadcast]::SendMessageTimeout(
                    [IntPtr]0xffff, 0x1a, [UIntPtr]::Zero, 'Environment', 0x2, 5000, [ref]$result)
            }
            if (!(Test-PathEntry $env:Path $Bin)) { $env:Path = Add-PathEntry $env:Path $Bin }
            return $changed
        }

        function Invoke-Teamup([string[]]$Arguments) {
            # All child arguments are fixed words or the validated channel.
            $start = [Diagnostics.ProcessStartInfo]::new($teamup, ($Arguments -join ' '))
            $start.UseShellExecute = $false
            $start.WorkingDirectory = $Dir
            $start.RedirectStandardOutput = $true
            $start.RedirectStandardError = $true
            $start.StandardOutputEncoding = [Text.Encoding]::UTF8
            $start.StandardErrorEncoding = [Text.Encoding]::UTF8
            $process = [Diagnostics.Process]::Start($start)
            try {
                $stdout = $process.StandardOutput.ReadToEndAsync()
                $stderr = $process.StandardError.ReadToEndAsync()
                $process.WaitForExit()
                return @{ Code = $process.ExitCode; Stdout = $stdout.Result; Stderr = $stderr.Result }
            } finally {
                $process.Dispose()
            }
        }

        function Assert-TeamupSuccess($Result) {
            if ($Result.Code -eq 0) { return }
            $reason = $Result.Stderr -split '\r?\n' |
                Where-Object { $_.Trim() -and $_ -cnotmatch 'update did not finish\z' } |
                Select-Object -Last 1
            if (!$reason) { $reason = 'it failed.' }
            throw $reason
        }

        if ($PSBoundParameters.ContainsKey('Channel') -and $Channel -cnotin @('stable', 'dev')) {
            Write-UsageError '-Channel must be stable or dev'
            return
        }
        $wantWebUI = $true
        $wantAgents = $true
        if ($PSBoundParameters.ContainsKey('Plugins')) {
            $items = @($Plugins -split ',')
            if ($items.Count -eq 0) { $items = @('') }
            if ($items.Count -eq 1 -and $items[0] -ceq 'none') {
                $wantWebUI = $false
                $wantAgents = $false
            } else {
                foreach ($item in $items) {
                    if ($item -cnotin @('webui', 'agents')) {
                        Write-UsageError "-Plugins takes webui, agents or none, not '$item'"
                        return
                    }
                }
                $wantWebUI = 'webui' -cin $items
                $wantAgents = 'agents' -cin $items
            }
        }

        $originalTls = [Net.ServicePointManager]::SecurityProtocol
        $originalEncoding = [Console]::OutputEncoding
        $originalProgress = $ProgressPreference
        $temp = $null
        $global:LASTEXITCODE = 1
        $step = 'Check this computer'
        try {
            [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
            $arch = $env:PROCESSOR_ARCHITECTURE
            if ($env:PROCESSOR_ARCHITEW6432) { $arch = $env:PROCESSOR_ARCHITEW6432 }
            if (![Environment]::Is64BitOperatingSystem -or $arch -ine 'AMD64') {
                throw "Teamup doesn't support Windows $arch yet."
            }
            $local = $env:LOCALAPPDATA
            if (!$local -or $local -notmatch '\A(?:[a-z]:[\\/]|[\\/]{2}[^\\/]+[\\/][^\\/]+)') {
                throw "LOCALAPPDATA isn't set."
            }
            try { $local = [IO.Path]::GetFullPath($local) } catch { throw "LOCALAPPDATA isn't set." }

            $step = 'Check tools'
            $tar = Join-Path $env:SystemRoot 'System32\tar.exe'
            if (![IO.File]::Exists($tar)) { throw "Windows' tar.exe is missing from $tar." }

            $step = 'Set up this folder'
            if (!$Dir) { $Dir = '.' }
            try {
                $Dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir)
                $Dir = [IO.Path]::GetFullPath($Dir)
            } catch {
                throw "couldn't open $Dir."
            }
            $isProject = [IO.File]::Exists((Join-Path $Dir '.teamup\project.json'))
            if ($isProject) {
                $step = 'Choose the release channel'
                $pin = Join-Path $Dir '.teamup\toolchain.json'
                $recorded = 'stable'
                if (Test-Path -LiteralPath $pin) { $recorded = Read-RecordedChannel $pin }
                if (!$Channel) { $Channel = $recorded }
            }
            $ask = !$Yes -and [Environment]::UserInteractive -and ![Console]::IsInputRedirected
            if (!$Channel) {
                $Channel = 'stable'
                if ($ask -and (Read-Choice 'Channel: stable or dev? [stable]' @('stable', 'dev')) -eq 'dev') {
                    $Channel = 'dev'
                }
            }
            if ($ask -and !$PSBoundParameters.ContainsKey('Plugins')) {
                $answers = @('y', 'yes', 'n', 'no')
                $wantWebUI = (Read-Choice 'Install the Web UI (the page you use in a browser)? [Y/n]' $answers) -notin @('n', 'no')
                $wantAgents = (Read-Choice 'Install the Agent manager (starts and runs agents for you)? [Y/n]' $answers) -notin @('n', 'no')
            }

            $step = 'Download teamup'
            $ProgressPreference = 'SilentlyContinue'
            [Net.ServicePointManager]::SecurityProtocol = $originalTls -bor [Net.SecurityProtocolType]::Tls12
            $temp = Join-Path ([IO.Path]::GetTempPath()) ('teamup-install-' + [Guid]::NewGuid().ToString('N'))
            try {
                $null = [IO.Directory]::CreateDirectory($temp)
            } catch {
                throw "couldn't make a temporary folder."
            }
            $api = $env:TEAMUP_RELEASE_API_BASE
            if (!$api) { $api = 'https://api.github.com/repos/4piu/agent-teamup/releases' }
            $release = Find-Release $api (Join-Path $temp 'page.json')
            if ($null -eq $release) { throw "no $Channel release for this computer yet." }
            $version = $release.Version
            $archive = Join-Path $temp $release.ArchiveName
            $sums = Join-Path $temp 'SHA256SUMS'
            Save-Https $release.ChecksumUrl $sums "couldn't download the checksums."
            Save-Https $release.ArchiveUrl $archive "couldn't download the release."
            $checksumRecord = '\A([0-9a-fA-F]{64})[ \t]+\*?' + [regex]::Escape($release.ArchiveName) + '\z'
            $wanted = @(
                foreach ($line in [IO.File]::ReadLines($sums)) {
                    if ($line -cmatch $checksumRecord) { $Matches[1] }
                }
            )
            $actual = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash
            if ($wanted.Count -ne 1 -or $wanted[0] -ine $actual) {
                throw "the download doesn't match its checksum."
            }
            [Console]::WriteLine("$tick Download teamup $version")

            $step = 'Install the teamup command'
            $unpacked = Join-Path $temp 'unpacked'
            $null = [IO.Directory]::CreateDirectory($unpacked)
            # Windows PowerShell wraps redirected native stderr in ErrorRecords.
            $ErrorActionPreference = 'Continue'
            try { & $tar -xzf $archive -C $unpacked teamup.exe 2>$null } finally { $ErrorActionPreference = 'Stop' }
            $exe = Get-Item -LiteralPath (Join-Path $unpacked 'teamup.exe') -Force -ErrorAction SilentlyContinue
            if ($LASTEXITCODE -ne 0 -or $null -eq $exe -or $exe.PSIsContainer -or
                ($exe.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
                throw "the download isn't a Teamup release."
            }
            $bin = Join-Path $local 'Programs\Teamup\bin'
            Install-Launcher $exe.FullName $bin
            [Console]::WriteLine("$tick Install the teamup command")
            $teamup = Join-Path $bin 'teamup.exe'

            $step = 'Update PATH'
            $addedPath = Add-UserPath $bin

            $step = 'Set up this folder'
            try { $null = [IO.Directory]::CreateDirectory($Dir) } catch { throw "couldn't open $Dir." }
            if ($isProject) {
                $null = Invoke-Teamup @('stop')
            } else {
                Assert-TeamupSuccess (Invoke-Teamup @('init'))
                [Console]::WriteLine("$tick Set up this folder")
            }
            $step = "Choose the $Channel channel"
            Assert-TeamupSuccess (Invoke-Teamup @('update', '--channel', $Channel))
            if (!$isProject) { [Console]::WriteLine("$tick Install Teamup $version ($Channel)") }

            $step = 'Set up Teamup'
            $setup = Invoke-Teamup @('setup')
            $lines = [IO.StringReader]::new($setup.Stdout)
            try {
                while ($null -ne ($line = $lines.ReadLine())) {
                    if (!$isProject -and $line -cin @("$dash Set up this folder (already done)", "$dash Install Teamup (already done)")) {
                        continue
                    }
                    [Console]::WriteLine($line)
                }
            } finally {
                $lines.Dispose()
            }
            Assert-TeamupSuccess $setup

            if ($wantWebUI) {
                $step = 'Install Web UI'
                Assert-TeamupSuccess (Invoke-Teamup @('install', 'webui@latest'))
                [Console]::WriteLine("$tick Install Web UI")
            }
            if ($wantAgents) {
                $step = 'Install Agent manager'
                Assert-TeamupSuccess (Invoke-Teamup @('install', 'session-manager@latest'))
                [Console]::WriteLine("$tick Install Agent manager")
            }

            [Console]::WriteLine("Teamup $version is ready in $Dir.")
            if ($wantWebUI) { [Console]::WriteLine('Open the page: teamup open') }
            if ($addedPath) { [Console]::WriteLine("Added $bin to your PATH. Open a new terminal to use teamup there.") }
            $global:LASTEXITCODE = 0
        } catch {
            [Console]::WriteLine("${cross} ${step}: $($_.Exception.Message)")
            $global:LASTEXITCODE = 1
        } finally {
            $ProgressPreference = $originalProgress
            [Net.ServicePointManager]::SecurityProtocol = $originalTls
            [Console]::OutputEncoding = $originalEncoding
            if ($temp -and [IO.Directory]::Exists($temp)) {
                Remove-Item -LiteralPath $temp -Recurse -Force -ErrorAction SilentlyContinue
            }
        }
    } @arguments
} @args
