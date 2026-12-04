cmake_minimum_required(VERSION 3.16)
project(vrc_zxing_wasm LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

if(NOT DEFINED ZXING_CPP_DIR)
    message(FATAL_ERROR "Set -DZXING_CPP_DIR=/path/to/zxing-cpp")
endif()

# zxing-cpp uses C++ exceptions internally for decoder control flow.
add_compile_options(-fwasm-exceptions -Os)

set(BUILD_SHARED_LIBS OFF CACHE BOOL "" FORCE)
set(ZXING_READERS ON CACHE BOOL "" FORCE)
set(ZXING_WRITERS OFF CACHE BOOL "" FORCE)
set(ZXING_EXAMPLES OFF CACHE BOOL "" FORCE)
set(ZXING_BLACKBOX_TESTS OFF CACHE BOOL "" FORCE)
set(ZXING_UNIT_TESTS OFF CACHE BOOL "" FORCE)
set(ZXING_INSTALL_TEST OFF CACHE BOOL "" FORCE)
set(ZXING_PYTHON_MODULE OFF CACHE BOOL "" FORCE)
set(ZXING_C_API OFF CACHE BOOL "" FORCE)
set(ZXING_USE_BUNDLED_ZINT OFF CACHE BOOL "" FORCE)

add_subdirectory("${ZXING_CPP_DIR}/core" "${CMAKE_BINARY_DIR}/zxing-core")

add_executable(zxing_reader zxing_wasm.cpp)
target_link_libraries(zxing_reader PRIVATE ZXing::ZXing)

set_target_properties(zxing_reader PROPERTIES
    SUFFIX ".wasm"
)

target_link_options(zxing_reader PRIVATE
    -fwasm-exceptions
    -Os
    -sWASM=1
    -sSTANDALONE_WASM=1
    -sALLOW_MEMORY_GROWTH=1
    -sINITIAL_MEMORY=16777216
    -sMAXIMUM_MEMORY=268435456
    "-sEXPORTED_FUNCTIONS=['_zxing_malloc','_zxing_free','_zxing_read_barcodes_lum']"
    -Wl,--no-entry
    -Wl,--export=zxing_malloc
    -Wl,--export=zxing_free
    -Wl,--export=zxing_read_barcodes_lum
)
