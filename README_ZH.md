# go-mosaic

[<img src="https://img.shields.io/github/license/esrrhs/go-mosaic">](https://github.com/esrrhs/go-mosaic)
[<img src="https://img.shields.io/github/languages/top/esrrhs/go-mosaic">](https://github.com/esrrhs/go-mosaic)
[<img src="https://img.shields.io/github/v/release/esrrhs/go-mosaic">](https://github.com/esrrhs/go-mosaic/releases)
[<img src="https://img.shields.io/github/downloads/esrrhs/go-mosaic/total">](https://github.com/esrrhs/go-mosaic/releases)
[<img src="https://img.shields.io/docker/pulls/esrrhs/go-mosaic">](https://hub.docker.com/repository/docker/esrrhs/go-mosaic)
[<img src="https://img.shields.io/github/actions/workflow/status/esrrhs/go-mosaic/go.yml?branch=master">](https://github.com/esrrhs/go-mosaic/actions)
[![Go Version](https://img.shields.io/github/go-mod/go-version/esrrhs/go-mosaic)](https://golang.org)

go-mosaic 是一个高效制作相片马赛克（蒙太奇拼贴照片）的命令行工具。利用图像处理算法，将海量素材小图通过颜色匹配与几何缩放，拼贴成一张宏观与细节兼备的艺术马赛克大图。

[English](./README.md)

## 特性

* **高性能与高并发**：使用多协程并发计算与图片缩放，全面支持多核 CPU。
* **内建嵌入式缓存**：采用现代化 bbolt 存储图片特征色彩与哈希，支持断点恢复；库中图片增删自动感知与缓存同步。
* **现代化 Go 技术栈**：基于 Go 1.26+，全并发无竞态安全（通过 `-race` 检查），提供标准单元测试与端到端集成测试。
* **多平台支持**：提供 Linux、macOS（含 Apple Silicon M系列）、Windows 等全平台交叉编译与 Docker 容器化支持。

## 快速上手

### 1. 编译或下载

* 从 [GitHub Releases](https://github.com/esrrhs/go-mosaic/releases) 下载适合您操作系统的预编译包。
* 或者直接使用 Go 本地构建：
  ```bash
  git clone https://github.com/esrrhs/go-mosaic.git
  cd go-mosaic
  make build
  ```

### 2. 执行拼贴

```bash
./go-mosaic -src input.png -target output.jpg -lib ./test
```

* `-src`：目标轮廓图（最终马赛克拼图的主题原图）。
* `-target`：输出马赛克大图路径（支持 `.png`、`.jpg`、`.jpeg`）。
* `-lib`：素材图库文件夹（组成马赛克微元的小图库，素材越丰富，拼图色彩与逼真度越高）。

### 3. Docker 使用

```bash
# 构建镜像
docker build -t go-mosaic:latest .

# 运行容器生成马赛克
docker run --rm -v $(pwd):/workspace go-mosaic:latest \
  -src /workspace/input.png \
  -target /workspace/output.png \
  -lib /workspace/test
```

## 参数说明

```text
Usage of go-mosaic:
  -avoid-repeat int
      avoid repeated filenames within tile radius (0 disables; 1 includes diagonals)
  -color-adjust float
      tile color correction strength 0..1 (0 disables; max shift 32 levels)
  -color-space string
      matching color space: rgb or lab (D65 CIE76) (default "rgb")
  -checkhash
    	check database pic hash (default true)
  -database string
    	cache database (default "./database.bin")
  -lib string
    	image lib path
  -libname string
    	image lib name in database (default "default")
  -maxsize int
    	pic max size in GB (default 4)
  -pixelsize int
    	pic scale size per one pixel (default 64)
  -scalealg string
    	pic scale function NearestNeighbor/ApproxBiLinear/BiLinear/CatmullRom (default "CatmullRom")
  -src string
    	src image path
  -srcsize int
    	src image auto scale pixel size (default 128)
  -target string
    	target image path
  -worker int
    	worker thread num (default 12)
```

## 可选的邻近去重与颜色匹配

新增效果**默认全部关闭**：`-avoid-repeat 0 -color-space rgb -color-adjust 0` 保留原有的快速 RGB 分箱索引、缓存、随机选图和随机水平翻转。无需迁移数据库，也不引入新依赖。

```bash
# 避免紧邻区域（含对角线）重复使用同一张素材
./go-mosaic -src input.png -target varied.png -lib ./test -avoid-repeat 1

# 感知色彩匹配 + 轻度调色；三个选项也可以单独使用
./go-mosaic -src input.png -target enhanced.png -lib ./test \
  -avoid-repeat 1 -color-space lab -color-adjust 0.25
```

* **`-avoid-repeat N`**：非负整数，默认 **0**（关闭）。按切比雪夫距离排除半径 N 内已使用的原始文件名。`1` 对应周围八个位置，`2` 对应 5×5 区域。先按从上到下、从左到右的顺序规划，再并发渲染，文件选择不受协程执行顺序影响；翻转不改变素材身份。会选择最近的**可用**素材，候选不限于同一 RGB。若图库太小或半径太大，所有文件均被排除，则退回不去重的最近素材，日志中的 `repeat-fallbacks` 记录回退次数。这是局部贪心规划，不是全局最优排布；内容相同但文件名不同的素材不视为同一张。
* **`-color-space rgb|lab`**：默认 **rgb**。`lab` 将库中已存储的平均 sRGB 转为 D65 CIELAB，以 CIE76 欧氏 Delta E 匹配，**不是** CIEDE2000。Lab 或去重查询使用对应色彩空间中的精确平衡 k-d 树，支持排除文件名；不把 RGB 剪枝界限用于 Lab。此规划器中距离相同按文件名决定。原有平均色计算（包括透明像素预乘 alpha 的处理）不变；采用的是“平均 RGB 转 Lab”，而非“逐像素 Lab 的平均值”。
* **`-color-adjust S`**：浮点数 **0..1**，默认 **0**（不调色）。素材缩放后，以 alpha 加权平均色为基准，向源像素颜色轻微平移非预乘 sRGB 通道。每通道偏移先限制在 **±32** 色阶，再乘 S，最终像素四舍五入并裁剪到 0..255。建议从 **0.25**（每通道最多 8 色阶）开始；`1` 最多偏移 32 色阶。这只是轻度色偏校正，不是覆盖原图、曝光校正，也不保证视觉上一定改善。保留 alpha，全透明像素仍透明，不修改输入或共享缓存的图片。设为 0 完全跳过调色。

增强模式在内存中保存素材排布，并按原始文件名缓存已解码、已缩放的素材，上限为 256 MiB 像素数据，超出时按最近最少使用淘汰，因此不会把超大图库全部以未压缩形式留在内存里。调色和翻转都会先复制再写入，不会修改缓存中的图片。默认 RGB 路径保持不变。增强生成仍可能比默认 RGB 匹配慢，尤其是磁盘缓存未命中，或几乎每块都使用不同素材时。随机水平翻转仍开启，因此不同运行的输出像素不一定完全相同。去重可能选择色差更大的素材，建议准备丰富的图库。可增大 `-pixelsize` 查看素材细节，或减小 `-srcsize` 控制输出尺寸。

## 开发与测试

```bash
# 运行单元测试与竞态检测
make test

# 代码静态检查
make vet

# 跨平台构建打包
make pack

# 清理构建产物
make clean
```

## 效果示例

| 原始目标图 | 马赛克生成大图 |
| :---: | :---: |
| ![input](input.png) | ![output](smalloutput.png) |
