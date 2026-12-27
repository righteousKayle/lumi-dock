package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"runtime"
)

func icon(active bool) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	ink := color.NRGBA{39, 193, 235, 255}
	if active {
		ink = color.NRGBA{255, 64, 80, 255}
	}
	for x := 0; x < 32; x++ {
		for y := 0; y < 32; y++ {
			if (2*x-31)*(2*x-31)+(2*y-31)*(2*y-31) < 958 {
				img.Set(x, y, ink)
				if (x >= 10 && x < 14 && y >= 8 && y < 23) || (x >= 10 && x < 23 && y >= 19 && y < 23) {
					img.Set(x, y, color.White)
				}
			}
		}
	}
	var data bytes.Buffer
	png.Encode(&data, img)
	if runtime.GOOS != "windows" {
		return data.Bytes()
	}
	head := []byte{0, 0, 1, 0, 1, 0, 32, 32, 0, 0, 1, 0, 32, 0, 0, 0, 0, 0, 22, 0, 0, 0}
	binary.LittleEndian.PutUint32(head[14:], uint32(data.Len()))
	return append(head, data.Bytes()...)
}
