/* hibresume トランポリン: BL31 が BL33 として EL2/MMU off で入る。x0 = パラメータブロック
 * (SPL が置く) か、U-Boot go 由来の値。ヘッダ (offset 8: "HRSM", 12: blob サイズ) は SPL の検証用。 */
	.section .text.start, "ax"
	.globl _start
_start:
	b	real_start
	nop
	.ascii	"HRSM"
	.word	_blob_size
	.word	1				/* version */
	.balign 16
real_start:
	msr	daifset, #0xf
	ldr	x9, =_stack_top
	mov	sp, x9
	bl	main				/* main(x0) — 戻らない前提。戻ったら停止 */
1:	wfe
	b	1b

	/* void mmu_on(u64 *l1): 恒等マップ (0-8GB、L1 1GB ブロック) で MMU+D/I キャッシュを EL2 で有効化 */
	.globl mmu_on
mmu_on:
	msr	ttbr0_el2, x0
	mov	x1, #0xff00			/* MAIR: attr0=Device-nGnRnE(0x00), attr1=Normal WB(0xff) */
	msr	mair_el2, x1
	ldr	x1, =0x80823519			/* TCR_EL2: RES1(31,23) PS=40bit(2<<16) TG0=4K SH0=inner(3<<12) ORGN0/IRGN0=WB(1<<10|1<<8) T0SZ=25 */
	msr	tcr_el2, x1
	dsb	sy
	isb
	tlbi	alle2
	dsb	sy
	isb
	mrs	x1, sctlr_el2
	orr	x1, x1, #(1 << 0)		/* M */
	orr	x1, x1, #(1 << 2)		/* C */
	orr	x1, x1, #(1 << 12)		/* I */
	msr	sctlr_el2, x1
	isb
	ret

	/* void jump_mmu_off(u64 target): 自領域を clean → MMU/C/I を落として飛ぶ (D キャッシュは呼び手が clean 済み) */
	.globl jump_mmu_off
jump_mmu_off:
	mov	x1, #0x50000000
	mov	x2, #0x50400000
1:	dc	cvac, x1
	add	x1, x1, #64
	cmp	x1, x2
	b.lo	1b
	dsb	sy
	ic	iallu
	dsb	sy
	isb
	mrs	x1, sctlr_el2
	bic	x1, x1, #(1 << 0)
	bic	x1, x1, #(1 << 2)
	bic	x1, x1, #(1 << 12)
	msr	sctlr_el2, x1
	isb
	tlbi	alle2
	dsb	sy
	isb
	br	x0
