ENTRY(_start)
SECTIONS {
	. = 0x50000000;
	.text : { KEEP(*(.text.start)) *(.text*) }
	.rodata : { *(.rodata*) }
	.data : { *(.data*) }
	. = ALIGN(16);
	_blob_size = . - 0x50000000;
	.bss : { *(.bss*) *(COMMON) }
	. = ALIGN(16);
	_end = .;
	_stack_top = 0x50400000;
}
