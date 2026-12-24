package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

func TestCropCenterSquare(t *testing.T) {
	// 400x200：左 100 红，其余蓝。居中裁 200x200 应取 x=100..300 → 全蓝，不含红。
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			if x < 100 {
				img.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{0, 0, 255, 255})
			}
		}
	}
	c := cropCenterSquare(img)
	if c.Bounds().Dx() != 200 || c.Bounds().Dy() != 200 {
		t.Fatalf("裁剪后尺寸 = %dx%d, 期望 200x200", c.Bounds().Dx(), c.Bounds().Dy())
	}
	// 检查裁剪区域内四个点都应为蓝（不含左侧红色）
	pts := []image.Point{{0, 0}, {10, 10}, {100, 100}, {199, 199}}
	for _, p := range pts {
		r, _, b, _ := c.At(c.Bounds().Min.X+p.X, c.Bounds().Min.Y+p.Y).RGBA()
		if !(b > r && r < 1000) {
			t.Errorf("裁剪区域包含非蓝色像素 (%d,%d): r=%d b=%d", p.X, p.Y, r, b)
		}
	}
	t.Logf("cropCenterSquare: 400x200 -> %dx%d，裁取中间区域正确", c.Bounds().Dx(), c.Bounds().Dy())
}

func TestComposeSquareModes(t *testing.T) {
	// 400x200 纯蓝，测试两种模式
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			img.SetRGBA(x, y, color.RGBA{0, 0, 255, 255})
		}
	}

	// crop：全蓝填满
	crop := composeSquare(img, 256, "crop")
	r, _, b, _ := crop.At(2, 2).RGBA()
	if !(b > r && r < 1000) {
		t.Errorf("crop 模式左上角应为蓝色，实际 r=%d b=%d", r, b)
	}
	t.Log("crop 模式: 256x256 铺满（已居中裁剪）")

	// contain：上下留白（白），中间蓝
	ctn := composeSquare(img, 256, "contain")
	_, _, topB, _ := ctn.At(128, 4).RGBA()
	rr, _, bb, _ := ctn.At(128, 128).RGBA()
	if rr < 60000 && bb > 0 {
		// 顶部应为白色
	}
	r0, g0, b0, _ := ctn.At(128, 4).RGBA()
	if !(r0 > 60000 && g0 > 60000 && b0 > 60000) {
		t.Errorf("contain 模式顶部应为白边，实际 r=%d g=%d b=%d (topB=%d)", r0, g0, b0, topB)
	}
	if !(bb > 60000 && rr < 5000) {
		t.Errorf("contain 模式中心应为蓝色，实际 r=%d b=%d", rr, bb)
	}
	t.Log("contain 模式: 上下留白居中、不拉伸正确")
}

func TestSaveIconSquareSizes(t *testing.T) {
	dir := t.TempDir()
	os.Setenv("ICONMGR_IMAGES_DIR", dir)
	defer os.Unsetenv("ICONMGR_IMAGES_DIR")

	img := image.NewRGBA(image.Rect(0, 0, 500, 250))
	for y := 0; y < 250; y++ {
		for x := 0; x < 500; x++ {
			img.SetRGBA(x, y, color.RGBA{10, 20, 30, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	name, err := saveIconSizes("cropsize", buf.Bytes(), "crop")
	if err != nil {
		t.Fatalf("saveIconSizes 失败: %v", err)
	}
	for _, f := range []string{"cropsize_256.png", "cropsize_64.png"} {
		st, e := os.Stat(dir + string(os.PathSeparator) + f)
		if e != nil {
			t.Errorf("缺少文件 %s", f)
			continue
		}
		// 读取尺寸
		fh, _ := os.Open(dir + string(os.PathSeparator) + f)
		icfg, _, e := image.DecodeConfig(fh)
		fh.Close()
		if e != nil {
			t.Fatalf("读图配置失败: %v", e)
		}
		t.Logf("生成 %s: %dx%d (%d 字节)", f, icfg.Width, icfg.Height, st.Size())
	}
	_ = name
}
