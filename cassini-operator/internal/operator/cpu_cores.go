package operator

import (
	"io/fs"
	"math/big"
	"os"
	"strconv"
	"strings"
)

var cpuTopologyFiles fs.FS = os.DirFS("/")

// physicalCoreLimit lowers a thread budget to the physical cores available to
// this process. A container can have a sparse CPU set and a separate, smaller
// CPU quota.
// Keep the original budget unless we can account for every allowed CPU.
func physicalCoreLimit(files fs.FS, budget int) int {
	status, err := fs.ReadFile(files, "proc/self/status")
	if err != nil {
		return budget
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		hex, ok := strings.CutPrefix(line, "Cpus_allowed:")
		if !ok {
			continue
		}
		// The kernel groups the hexadecimal affinity mask into 32-bit words.
		allowed, ok := new(big.Int).SetString(strings.ReplaceAll(strings.TrimSpace(hex), ",", ""), 16)
		if !ok || allowed.Sign() <= 0 {
			return budget
		}
		cores := make(map[string]bool)
		for cpu := 0; cpu < allowed.BitLen(); cpu++ {
			if allowed.Bit(cpu) == 0 {
				continue
			}
			// All hardware threads of one core report the same list, including
			// any siblings outside the container. Only count the allowed CPUs.
			path := "sys/devices/system/cpu/cpu" + strconv.Itoa(cpu) + "/topology/core_cpus_list"
			data, err := fs.ReadFile(files, path)
			key := strings.TrimSpace(string(data))
			if err != nil || key == "" {
				return budget
			}
			cores[key] = true
			if len(cores) >= budget {
				return budget
			}
		}
		return len(cores)
	}
	return budget
}
