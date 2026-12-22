import os
import sys


def fail(message):
    print(f"::error::privacyScreen.py: {message}", file=sys.stderr)
    sys.exit(1)


def convert_png_to_cpp(input_file, output_file, array_name="g_img"):
    # Issue #30 finding 34: a missing or empty input must abort the build
    # instead of silently producing no img.cpp.
    if not os.path.exists(input_file):
        fail(f"{input_file} not found")

    with open(input_file, "rb") as f:
        data = f.read()
    if not data:
        fail(f"{input_file} is empty")

    with open(output_file, "w") as f:
        f.write('#include "pch.h"\n')
        f.write('#include "./img.h"\n\n')
        f.write(f"const unsigned char {array_name}[] = {{\n")

        for i in range(0, len(data), 20):
            chunk = data[i : i + 20]
            hex_chunk = [f"0x{b:02x}" for b in chunk]
            
            line = ", ".join(hex_chunk)
            
            if i + 20 < len(data):
                f.write(f"{line},\n")
            else:
                f.write(f"{line}\n")

        f.write("};\n\n")
        f.write(f"const long long {array_name}Len = sizeof({array_name});\n")

    if os.path.getsize(output_file) == 0:
        fail(f"failed to write {output_file}")

    #print(f"Successfully converted {input_file} to {output_file}")

convert_png_to_cpp("privacy.png", "img.cpp")
