# ox-stt against a whisper.cpp tree (whisper + parakeet libraries), or ox-gigaam, the same server source against a
# transcribe.cpp tree: two configures, never both in one, since each tree brings its own ggml. engine/build.sh
# passes the tree and the same ggml options as the tts-server build. -DTINYASR_LIB (with WHISPER_SRC, whose Silero VAD
# it uses on the CPU) configures ox-tinyasr alone, the same server source on libtinyasr.a.
cmake_minimum_required(VERSION 3.14)
project(ox-stt C CXX)

set(WHISPER_SRC "" CACHE PATH "whisper.cpp source tree")
set(TRANSCRIBE_SRC "" CACHE PATH "transcribe.cpp source tree")
set(TINYASR_LIB "" CACHE FILEPATH "libtinyasr.a (engine/want-tinyasr.sh); needs TINYASR_INCLUDE and TINYASR_GEN_DIR")
set(TINYASR_INCLUDE "" CACHE PATH "the TinyASR source tree's include directory")
set(TINYASR_GEN_DIR "" CACHE PATH "directory holding the generated silero_vad_onnx.h")
set(HTTPLIB_DIR "" CACHE PATH "directory holding httplib.h, for the transcribe.cpp build (whisper.cpp/examples/server)")
if ((WHISPER_SRC AND TRANSCRIBE_SRC) OR NOT (WHISPER_SRC OR TRANSCRIBE_SRC))
    message(FATAL_ERROR "set exactly one of -DWHISPER_SRC=<whisper.cpp tree> and -DTRANSCRIBE_SRC=<transcribe.cpp tree>")
endif()

find_package(Threads REQUIRED)

if (TINYASR_LIB)
    add_subdirectory(${WHISPER_SRC} whisper EXCLUDE_FROM_ALL)
    add_executable(ox-tinyasr ox-stt.cpp ../tinyasr/recognizer.cpp)
    target_compile_features(ox-tinyasr PRIVATE cxx_std_17)
    target_compile_definitions(ox-tinyasr PRIVATE OX_STT_TINYASR)
    target_include_directories(ox-tinyasr PRIVATE ${WHISPER_SRC}/examples/server ../tinyasr ${TINYASR_INCLUDE}
        ${TINYASR_GEN_DIR})
    target_link_libraries(ox-tinyasr PRIVATE ${TINYASR_LIB} whisper Threads::Threads)
elseif (WHISPER_SRC)
    add_subdirectory(${WHISPER_SRC} whisper EXCLUDE_FROM_ALL)
    add_executable(ox-stt ox-stt.cpp)
    target_compile_features(ox-stt PRIVATE cxx_std_17)
    target_include_directories(ox-stt PRIVATE ${WHISPER_SRC}/examples/server)  # vendored httplib.h
    target_link_libraries(ox-stt PRIVATE whisper parakeet Threads::Threads)
else()
    set(TRANSCRIBE_BUILD_TESTS OFF CACHE BOOL "")
    set(TRANSCRIBE_BUILD_EXAMPLES OFF CACHE BOOL "")
    add_subdirectory(${TRANSCRIBE_SRC} transcribe EXCLUDE_FROM_ALL)
    # the library's own BUILD_INTERFACE include path is ${CMAKE_SOURCE_DIR}/include, which is ours when it is a
    # subdirectory: name its headers for the library and for us
    target_include_directories(transcribe PRIVATE ${TRANSCRIBE_SRC}/include)
    add_executable(ox-gigaam ox-stt.cpp)
    target_compile_features(ox-gigaam PRIVATE cxx_std_17)
    target_compile_definitions(ox-gigaam PRIVATE OX_STT_GIGAAM)
    target_include_directories(ox-gigaam PRIVATE ${HTTPLIB_DIR} ${TRANSCRIBE_SRC}/include)
    target_link_libraries(ox-gigaam PRIVATE transcribe Threads::Threads)
endif()

# standalone: segmenter.h, edge_pad.h, redecode.h, boost.h and ../common/wav_reader.h have no whisper/ggml/httplib deps, so these also build
# on any host with a C++17 compiler (the CI gate compiles them directly)
add_executable(segmenter-test segmenter_test.cpp)
target_compile_features(segmenter-test PRIVATE cxx_std_17)
add_executable(edge-pad-test edge_pad_test.cpp)
target_compile_features(edge-pad-test PRIVATE cxx_std_17)
add_executable(redecode-test redecode_test.cpp)
target_compile_features(redecode-test PRIVATE cxx_std_17)
add_executable(wav-reader-test ../common/wav_reader_test.cpp)
target_compile_features(wav-reader-test PRIVATE cxx_std_17)
add_executable(boost-test boost_test.cpp)
target_compile_features(boost-test PRIVATE cxx_std_17)
add_executable(terms-wire-test terms_wire_test.cpp)
target_compile_features(terms-wire-test PRIVATE cxx_std_17)
add_executable(words-test words_test.cpp)
target_compile_features(words-test PRIVATE cxx_std_17)
