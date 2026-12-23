# The app links the CPU backend statically into one dylib per architecture.
# -arch x86_64h already enables AVX2, FMA, F16C and BMI2 in Apple Clang.
set(zi_intel_root "${CMAKE_CURRENT_LIST_DIR}/..")
target_include_directories(ggml-cpu PRIVATE "${zi_intel_root}/cpu" "${zi_intel_root}/cpu/x86_64")
target_sources(ggml-cpu PRIVATE "${zi_intel_root}/cpu/x86_64/conv0.cpp")
target_compile_definitions(ggml-cpu PRIVATE ZI_AVX2_QK ZI_CONV0 ZI_APPLE_INTEL ZI_F32_ROWS ZI_Q8_K)
set_source_files_properties("${zi_intel_root}/cpu/x86_64/conv0.cpp" TARGET_DIRECTORY ggml-cpu
  PROPERTIES COMPILE_OPTIONS -ffp-contract=off)

if(ZI_KERNEL_TESTS)
  add_executable(check-cohere-kernels "${zi_intel_root}/tests/x86_64.cpp")
  set_target_properties(check-cohere-kernels PROPERTIES RUNTIME_OUTPUT_DIRECTORY "${CMAKE_BINARY_DIR}")
  target_compile_features(check-cohere-kernels PRIVATE cxx_std_17)
  target_compile_definitions(check-cohere-kernels PRIVATE ZI_APPLE_INTEL ZI_TEST_Q8_K)
  target_include_directories(check-cohere-kernels PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/ggml/src")
  target_link_libraries(check-cohere-kernels PRIVATE ggml-cpu ggml-base)
endif()
