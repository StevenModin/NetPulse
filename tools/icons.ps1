# Render the NetPulse mark and PNG-backed ICO on Windows with System.Drawing.
Add-Type -AssemblyName System.Drawing
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
$sizes = 16,20,24,32,40,48,64,128,256
$images = foreach ($size in $sizes) {
    # Draw on a 64-unit grid. At tray sizes use a wider gap and simpler pulse.
    $small = $size -le 24
    $bitmap = [Drawing.Bitmap]::new($size*8,$size*8)
    $g = [Drawing.Graphics]::FromImage($bitmap)
    $g.SmoothingMode = 'AntiAlias'
    $g.ScaleTransform($size/8,$size/8)
    $blue = [Drawing.Drawing2D.LinearGradientBrush]::new([Drawing.Rectangle]::new(0,0,64,64),'#28C9FF','#246CFF',90)
    $pulse = [Drawing.Drawing2D.LinearGradientBrush]::new([Drawing.Rectangle]::new(0,0,64,64),'#00B8EF','#00E39C',0)
    $pen = [Drawing.Pen]::new($blue,7)
    $pen.StartCap = $pen.EndCap = $pen.LineJoin = 'Round'
    $angle = if ($small) { 28 } else { 27 }
    foreach ($start in 0,180) {
        $g.DrawArc($pen,6,6,52,52,($start+$angle),(180-2*$angle))
    }
    $pen.Brush = $pulse
    $pen.Width = if ($small) { 6 } else { 5.5 }
    $points = if ($small) { 6,32,20,32,27,20,37,44,44,32,58,32 }
              else { 7,32,20,32,27,18,37,46,44,32,58,32 }
    $path = for ($i=0; $i -lt $points.Length; $i+=2) {
        [Drawing.Point]::new($points[$i],$points[$i+1])
    }
    $g.DrawLines($pen,[Drawing.Point[]]$path)
    if (!$small) { $g.FillEllipse($pulse,2,27,10,10) }
    $result = [Drawing.Bitmap]::new($size,$size)
    $canvas = [Drawing.Graphics]::FromImage($result)
    $canvas.InterpolationMode = 'HighQualityBicubic'
    $canvas.PixelOffsetMode = 'HighQuality'
    $canvas.DrawImage($bitmap,0,0,$size,$size)
    $stream = [IO.MemoryStream]::new()
    $result.Save($stream,[Drawing.Imaging.ImageFormat]::Png)
    ,$stream.ToArray()
    foreach ($item in $stream,$canvas,$result,$pen,$pulse,$blue,$g,$bitmap) { $item.Dispose() }
}
[IO.File]::WriteAllBytes("$root/icon.png",$images[-1])
[IO.File]::WriteAllBytes("$root/tray.png",$images[2])
$writer = [IO.BinaryWriter]::new([IO.File]::Create("$root/icon.ico"))
try {
    $writer.Write([byte[]](0,0,1,0,$sizes.Length,0))
    $offset = 6 + 16*$sizes.Length
    for ($i=0; $i -lt $sizes.Length; $i++) {
        $side = $sizes[$i] % 256
        $writer.Write([byte[]]($side,$side,0,0,1,0,32,0))
        $writer.Write($images[$i].Length)
        $writer.Write($offset)
        $offset += $images[$i].Length
    }
    foreach ($data in $images) { $writer.Write($data) }
} finally { $writer.Dispose() }
