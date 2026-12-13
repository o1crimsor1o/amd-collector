package collector

import "github.com/o1crimsor1o/amd-collector/internal/expo"

// metric is a metric family definition. Keeping them in one table keeps the
// type and help text consistent everywhere a family is emitted.
type metric struct {
	name, typ, help string
}

func gaugeDef(name, help string) metric   { return metric{"amdgpu_" + name, expo.Gauge, help} }
func counterDef(name, help string) metric { return metric{"amdgpu_" + name, expo.Counter, help} }

// selfGaugeDef defines a family about the exporter itself rather than the hardware.
func selfGaugeDef(name, help string) metric { return metric{"amd_collector_" + name, expo.Gauge, help} }

// cpuGaugeDef and cpuCounterDef define CPU families, which get their own
// prefix because they don't describe a GPU.
func cpuGaugeDef(name, help string) metric   { return metric{"amdcpu_" + name, expo.Gauge, help} }
func cpuCounterDef(name, help string) metric { return metric{"amdcpu_" + name, expo.Counter, help} }

// Exporter-level.
var (
	mBuildInfo      = selfGaugeDef("build_info", "Exporter build information.")
	mScrapeDuration = selfGaugeDef("scrape_duration_seconds", "Time taken to collect all metrics.")
	mDiscoveryOK    = gaugeDef("discovery_success", "1 if listing /sys/class/drm succeeded.")
	mCards          = gaugeDef("cards", "Number of amdgpu cards found.")
	mProcDropped    = gaugeDef("process_series_dropped", "Processes not reported because --collector.process-limit was reached.")
	mScrapeErrors   = gaugeDef("scrape_errors", "Unexpected read or parse errors for this card during this scrape.")
)

// Card identity and state.
var (
	mCardInfo         = gaugeDef("card_info", "Static card identity; value is always 1.")
	mRuntimeSuspended = gaugeDef("runtime_suspended", "1 if the GPU is in runtime PM suspend (BOCO/BACO).")
	mPerfLevel        = gaugeDef("performance_level", "power_dpm_force_performance_level; value is always 1.")
)

// Driver sysfs attributes.
var (
	mGPUBusy       = gaugeDef("gpu_busy_ratio", "Graphics engine busy fraction (gpu_busy_percent / 100).")
	mMemBusy       = gaugeDef("memory_busy_ratio", "Memory controller busy fraction (mem_busy_percent / 100).")
	mMemTotal      = gaugeDef("memory_total_bytes", "Size of a memory pool (mem_info_<pool>_total).")
	mMemUsed       = gaugeDef("memory_used_bytes", "Used bytes of a memory pool (mem_info_<pool>_used).")
	mPCIeSpeed     = gaugeDef("pcie_link_speed_gts", "PCIe link speed of the GPU function in GT/s (current_link_speed).")
	mPCIeWidth     = gaugeDef("pcie_link_width_lanes", "PCIe link width of the GPU function (current_link_width).")
	mPCIeMaxSpeed  = gaugeDef("pcie_link_max_speed_gts", "Maximum PCIe link speed in GT/s (max_link_speed).")
	mPCIeMaxWidth  = gaugeDef("pcie_link_max_width_lanes", "Maximum PCIe link width (max_link_width).")
	mDPMLevel      = gaugeDef("dpm_current_level", "Active DPM level from pp_dpm_<clock>; -1 is deep sleep.")
	mDPMClock      = gaugeDef("dpm_current_clock_hz", "Frequency of the active DPM level.")
	mDPMMaxClock   = gaugeDef("dpm_max_clock_hz", "Highest frequency in the DPM table. Boost clocks can exceed it.")
	mDPMLevelCount = gaugeDef("dpm_levels", "Number of DPM levels, excluding deep sleep.")
)

// hwmon.
var (
	mTemp        = gaugeDef("temperature_celsius", "hwmon temperature (tempN_input).")
	mTempCrit    = gaugeDef("temperature_critical_celsius", "hwmon critical temperature (tempN_crit).")
	mTempEmerg   = gaugeDef("temperature_emergency_celsius", "hwmon emergency temperature (tempN_emergency).")
	mPower       = gaugeDef("power_watts", "hwmon power draw (powerN_input, or powerN_average on older GPUs).")
	mPowerCap    = gaugeDef("power_cap_watts", "Current power limit (powerN_cap).")
	mPowerCapMax = gaugeDef("power_cap_max_watts", "Maximum settable power limit (powerN_cap_max).")
	mPowerCapDef = gaugeDef("power_cap_default_watts", "Default power limit (powerN_cap_default).")
	mFanRPM      = gaugeDef("fan_speed_rpm", "Fan speed (fanN_input).")
	mFanMaxRPM   = gaugeDef("fan_max_rpm", "Maximum fan speed (fanN_max).")
	mFanPWM      = gaugeDef("fan_pwm_ratio", "Fan PWM duty cycle (pwmN / 255).")
	mClock       = gaugeDef("clock_hz", "Current clock frequency (freqN_input).")
	mVoltage     = gaugeDef("voltage_volts", "Voltage rail (inN_input).")
)

// SMU gpu_metrics table.
var (
	mSMUInfo        = gaugeDef("smu_metrics_info", "gpu_metrics table revision; value is always 1.")
	mSMUTemp        = gaugeDef("smu_temperature_celsius", "Temperature reported by SMU firmware.")
	mSMUActivity    = gaugeDef("smu_activity_ratio", "Average engine activity reported by SMU firmware (0-1).")
	mSMUPower       = gaugeDef("smu_socket_power_watts", "Average socket power reported by SMU firmware.")
	mSMUEnergy      = counterDef("smu_energy_accumulator_total", "Raw SMU energy accumulator. Units are ASIC-specific (often 15.259 uJ); prefer rate() comparisons.")
	mSMUClock       = gaugeDef("smu_clock_hz", "Clock frequency reported by SMU firmware. On RDNA4 the uclk average is twice the actual clock.")
	mSMUFan         = gaugeDef("smu_fan_speed_rpm", "Fan speed reported by SMU firmware.")
	mSMUPCIeWidth   = gaugeDef("smu_pcie_link_width_lanes", "PCIe link width as seen by the SMU (the real slot link).")
	mSMUPCIeSpeed   = gaugeDef("smu_pcie_link_speed_gts", "PCIe link speed in GT/s as seen by the SMU (the real slot link).")
	mSMUVoltage     = gaugeDef("smu_voltage_volts", "Voltage rail reported by SMU firmware.")
	mSMUThrottleRaw = gaugeDef("smu_throttle_status", "ASIC-specific throttle bitmask (throttle_status).")
	mSMUThrottle    = gaugeDef("smu_throttle_active", "1 if the given throttler is currently limiting the GPU.")
)

// Per-process (fdinfo).
var (
	mProcEngine = counterDef("process_engine_seconds_total", "Cumulative engine busy time of a process (drm-engine-<engine>).")
	mProcMemory = gaugeDef("process_memory_bytes", "GPU memory of a process (drm-<kind>-<region>). Regions other than vram and gtt appear only when used.")
)

// Extra driver sysfs.
var (
	mFirmware     = gaugeDef("firmware_info", "Firmware version from device/fw_version; value is always 1.")
	mPCIeReplays  = counterDef("pcie_replays_total", "PCIe link-layer replays (pcie_replay_count). A rising count points at the riser, slot or signal integrity.")
	mPowerProfile = gaugeDef("power_profile_active", "1 for the active workload profile in pp_power_profile_mode, 0 for the others.")
	mRASErrors    = counterDef("ras_errors_total", "RAS error count from device/ras/<block>_err_count (ue, ce, de).")
)

// AMDGPU_INFO ioctl.
var (
	mIoctlOK       = gaugeDef("ioctl_success", "1 if the render node could be opened and answered AMDGPU_INFO queries.")
	mDeviceInfo    = gaugeDef("device_info", "Hardware identity from AMDGPU_INFO_DEV_INFO; value is always 1.")
	mComputeUnits  = gaugeDef("compute_units", "Active compute units.")
	mShaderEngines = gaugeDef("shader_engines", "Shader engines.")
	mRBPipes       = gaugeDef("render_backends", "Render backend (ROP) pipes.")
	mWavefront     = gaugeDef("wavefront_size", "Native wavefront size.")
	mVRAMBusWidth  = gaugeDef("vram_bus_width_bits", "VRAM bus width.")
	mDevMaxClock   = gaugeDef("device_max_clock_hz", "Maximum clock the driver will use.")
	mDevMinClock   = gaugeDef("device_min_clock_hz", "Minimum clock the driver will use.")
	mCacheBytes    = gaugeDef("cache_bytes", "Cache size by level (l0 per CU, l1 per shader array, l2 and infinity cache per GPU).")
	mPCIeSupGen    = gaugeDef("pcie_supported_generation", "Highest PCIe generation supported by both the GPU and the platform.")
	mPCIeSupLanes  = gaugeDef("pcie_supported_lanes", "Widest PCIe link supported by both the GPU and the platform.")
	mIPInfo        = gaugeDef("ip_info", "Hardware IP block version; value is always 1.")
	mIPInstances   = gaugeDef("ip_instances", "Instances of a hardware IP block.")
	mIPRings       = gaugeDef("ip_rings", "Available rings (hardware queues) of a hardware IP block.")
	mVBIOS         = gaugeDef("vbios_info", "VBIOS identity from AMDGPU_INFO_VBIOS; value is always 1.")
	mMemUsable     = gaugeDef("memory_usable_bytes", "Usable size of a memory pool after driver reservations.")
	mMemMaxAlloc   = gaugeDef("memory_max_allocation_bytes", "Largest single buffer the driver will currently allow in a pool.")
	mVRAMLost      = counterDef("vram_lost_total", "Times VRAM contents were lost, i.e. GPU resets that lost VRAM.")
	mEvictions     = counterDef("buffer_evictions_total", "Buffer evictions out of VRAM (memory pressure).")
	mBytesMoved    = counterDef("buffer_moved_bytes_total", "Bytes the memory manager moved between VRAM and GTT.")
	mCPUPageFaults = counterDef("vram_cpu_page_faults_total", "CPU page faults on VRAM buffers.")
	mRASFeature    = gaugeDef("ras_feature_enabled", "1 if RAS error detection is enabled for a block.")
)

// KFD (ROCm/HIP/OpenCL compute processes).
var (
	mKFDVRAM     = gaugeDef("kfd_process_vram_bytes", "VRAM allocated by a compute process.")
	mKFDSDMA     = counterDef("kfd_process_sdma_seconds_total", "Cumulative SDMA (copy engine) busy time of a compute process.")
	mKFDEvicted  = counterDef("kfd_process_evicted_seconds_total", "Total time a compute process's queues were evicted.")
	mKFDCU       = gaugeDef("kfd_process_cu_occupancy", "Compute units currently running a compute process's waves.")
	mKFDFaults   = counterDef("kfd_process_page_faults_total", "GPU page faults (SVM) of a compute process.")
	mKFDPagesIn  = counterDef("kfd_process_pages_in_total", "Pages migrated to VRAM for a compute process.")
	mKFDPagesOut = counterDef("kfd_process_pages_out_total", "Pages migrated out of VRAM for a compute process.")
)

// AMD CPU.
var (
	mCPUInfo         = cpuGaugeDef("info", "CPUID family and model (decimal); value is always 1.")
	mCPUTemp         = cpuGaugeDef("temperature_celsius", "k10temp temperature. tctl is the fan-control value and can include an offset; tccdN is a core die.")
	mCPUPState       = cpuGaugeDef("pstate_info", "amd_pstate driver mode and preferred-core state; value is always 1.")
	mCPUPreference   = cpuGaugeDef("energy_performance_preference", "energy_performance_preference of a logical CPU; value is always 1.")
	mCPURanking      = cpuGaugeDef("preferred_core_ranking", "Preferred-core ranking of a logical CPU; the scheduler favours higher values.")
	mCPUVCache       = cpuGaugeDef("vcache_mode", "3D V-Cache preference (frequency or cache); value is always 1.")
	mCPURAPLOK       = cpuGaugeDef("rapl_success", "1 if the RAPL package energy counter could be read. Present only with --collector.cpu-power.")
	mCPUEnergy       = cpuCounterDef("package_energy_joules_total", "Energy used by a CPU package (RAPL); rate() gives watts. Wraps to 0 at about 65.5 kJ.")
	mCPUScrapeErrors = cpuGaugeDef("scrape_errors", "Unexpected CPU read or parse errors during this scrape.")
)
