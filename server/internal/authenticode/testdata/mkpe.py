"""Write a minimal valid PE32+ (x64) executable: headers + one .text section.

Used only as a test fixture for Authenticode parsing; it is never executed.
"""
import struct, sys

FILE_ALIGN, SECT_ALIGN = 0x200, 0x1000
code = b"\xc3" + b"\x00" * (FILE_ALIGN - 1)          # `ret`, padded to one file block

dos = bytearray(0x80)
dos[0:2] = b"MZ"
struct.pack_into("<I", dos, 0x3C, 0x80)               # e_lfanew

coff = struct.pack("<HHIIIHH", 0x8664, 1, 0, 0, 0, 240, 0x0022)   # x64, 1 section, PE32+ opt hdr
opt = bytearray(240)
struct.pack_into("<H", opt, 0, 0x20B)                 # PE32+
struct.pack_into("<I", opt, 16, SECT_ALIGN)           # AddressOfEntryPoint
struct.pack_into("<I", opt, 20, SECT_ALIGN)           # BaseOfCode
struct.pack_into("<Q", opt, 24, 0x140000000)          # ImageBase
struct.pack_into("<II", opt, 32, SECT_ALIGN, FILE_ALIGN)
struct.pack_into("<HH", opt, 40, 6, 0)                # OS version
struct.pack_into("<HH", opt, 48, 6, 0)                # subsystem version
struct.pack_into("<I", opt, 56, 2 * SECT_ALIGN)       # SizeOfImage
struct.pack_into("<I", opt, 60, FILE_ALIGN)           # SizeOfHeaders
struct.pack_into("<H", opt, 68, 3)                    # Subsystem: console
struct.pack_into("<H", opt, 70, 0x8160)               # DllCharacteristics
struct.pack_into("<QQQQ", opt, 72, 0x100000, 0x1000, 0x100000, 0x1000)
struct.pack_into("<I", opt, 108, 16)                  # NumberOfRvaAndSizes

sect = struct.pack("<8sIIIIIIHHI", b".text", len(code), SECT_ALIGN, len(code),
                   FILE_ALIGN, 0, 0, 0, 0, 0x60000020)
hdr = bytes(dos) + b"PE\0\0" + coff + bytes(opt) + sect
hdr += b"\0" * (FILE_ALIGN - len(hdr))
open(sys.argv[1], "wb").write(hdr + code)
