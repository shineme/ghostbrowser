// Package seeddata 内嵌上一轮实测产出的画像池素材。
//
// 三份 TSV 都是实测数据，不是手写的：
//   - kernel_gpu_table.tsv     内核 seed 池穷举（2500 连续 + 5000 随机种子，零失败）
//     => 45 型号 / 57 完整串，PCI id 全对，驱动号全缺，AMD 为 0
//   - upstream_gpu_table.tsv   上游 /fingerprint_general 限速跑满 2000 次
//     => 43 串 / 12 型号，驱动号全有，含 AMD，但 20.8% 不自洽
//   - gpu_model_driver_map.tsv 型号 -> 候选驱动号（受「后端同源」与「发售年代」双约束）
//     => 用来补内核池唯一那个洞
package seeddata

import _ "embed"

//go:embed kernel_gpu_table.tsv
var KernelGPU []byte

//go:embed upstream_gpu_table.tsv
var UpstreamGPU []byte

//go:embed gpu_model_driver_map.tsv
var DriverMap []byte
