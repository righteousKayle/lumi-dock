# No screen access. Catch missing H.264 SPS/PPS in fragmented MP4 on Windows.
param([string]$FFmpeg = "$PSScriptRoot\..\dist\windows\ffmpeg.exe")
$ErrorActionPreference = 'Stop'
$output = Join-Path ([IO.Path]::GetTempPath()) ("lumidock-test-" + [guid]::NewGuid() + ".mp4")
try {
    & $FFmpeg -v error -n -f lavfi -i 'testsrc2=s=1920x1080:r=24,format=nv12' -t 8 -an -c:v h264_mf -hw_encoding 1 -b:v 8M -r 24 -g 48 -movflags +frag_keyframe+delay_moov+default_base_moof $output
    if ($LASTEXITCODE -ne 0) { throw "Hardware encoder unavailable or failed" }
    $progress = & $FFmpeg -v error -xerror -i $output -progress pipe:1 -f null -
    if ($LASTEXITCODE -ne 0 -or $progress -notcontains 'frame=192') { throw "Could not decode 192 frames" }
    Write-Output 'Windows Media Foundation MP4 passed.'
} finally {
    if (Test-Path $output) { Remove-Item -LiteralPath $output }
}
