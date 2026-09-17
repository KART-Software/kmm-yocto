/* hibresume トランポリン: swsusp(nocompress) 像を staging 域から本来の PFN へ散布し、
 * カーネルの cpu_resume (PSCI 復帰入口, MMU off/EL2) へ飛ぶ。BL31 の後 (EL2) で走る。
 * 入口 x0 = struct hr_params* (SPL が HR_PARAM_ADDR に置く。U-Boot go 経由なら固定番地を見る)。 */
typedef unsigned long u64; typedef unsigned int u32; typedef unsigned char u8;
#define P 4096UL
#define SHIM_LO 0x50000000UL
#define SHIM_HI 0x50400000UL
#define HR_PARAM_ADDR 0x50010000UL
#define HR_MAGIC 0x4d53524850415241UL             /* "ARAPHRSM" */
#define UART 0x30890000UL              /* UART2 = ttymxc1 (SPL/U-Boot 初期化済み) */
#define GICD 0x38800000UL
#define GICR_RD 0x38880000UL
#define GICR_SGI 0x38890000UL
#define VA_SWAPPER_PG_DIR 0xffff800081327000UL
#define VA_CPU_RESUME     0xffff800081323038UL
#define ZERO_FLAG (1UL << 63)
#define END_OF_MAP (~0UL)
struct hr_params { u64 magic, staging, loaded, verbose, uboot_lo, uboot_hi; };
static inline u32 rd32(u64 a){ return *(volatile u32 *)a; }
static inline void wr32(u64 a, u32 v){ *(volatile u32 *)a = v; }
static inline u64 cnt(void){ u64 v; __asm__ volatile("mrs %0, cntpct_el0" : "=r"(v)); return v; }
static inline u64 cntfrq(void){ u64 v; __asm__ volatile("mrs %0, cntfrq_el0" : "=r"(v)); return v; }
static void putc(char c){ while (rd32(UART + 0xb4) & (1u << 4)); wr32(UART + 0x40, c); }
static void puts(const char *s){ for (; *s; s++){ if (*s == '\n') putc('\r'); putc(*s);} }
static void puthex(u64 v){ static const char h[] = "0123456789abcdef"; int i, st = 0; puts("0x");
	for (i = 60; i >= 0; i -= 4){ int d = (v >> i) & 15; if (d || st || i == 0){ putc(h[d]); st = 1; } } }
static void putdec(u64 v){ char b[24]; int i = 23; b[i] = 0; do { b[--i] = '0' + v % 10; v /= 10; } while (v); puts(b + i); }
void *memcpy(void *d, const void *s, u64 n){ u64 *D = d; const u64 *S = s; for (n /= 8; n; n--) *D++ = *S++; return d; }
void *memset(void *d, int c, u64 n){ u64 *D = d; u64 v = (u8)c; v |= v << 8; v |= v << 16; v |= v << 32; for (n /= 8; n; n--) *D++ = v; return d; }
static void clean_range(u64 a, u64 n){ for (u64 e = a + n; a < e; a += 64) __asm__ volatile("dc cvac, %0" :: "r"(a)); }
extern void jump_mmu_off(u64 target); extern void mmu_on(u64 *l1);
static u64 __attribute__((aligned(4096))) l1[512];     /* 恒等マップ: 1GB ブロック × 8 */

static u64 staging, loaded, verbose;
static u64 pg(u64 n){ return staging + n * P; }
struct cur { u64 *mp; int i; };
static u64 next_entry(struct cur *c){
	if (c->i == 511){ u64 nx = c->mp[511]; if (!nx || nx >= loaded / P) return 0; c->mp = (u64 *)pg(nx); c->i = 0; }
	return c->mp[c->i++];
}
static const u64 ram[][2] = { {0x40000000UL,0x92400000UL},{0x94400000UL,0xbfe00000UL},{0xc0000000UL,0x100000000UL},{0x110000000UL,0x140000000UL} };
static int in_ram(u64 pa){ for (unsigned i = 0; i < 4; i++) if (pa >= ram[i][0] && pa + P <= ram[i][1]) return 1; return 0; }
static int overlaps(u64 pa, u64 lo, u64 hi){ return pa + P > lo && pa < hi; }
static u64 *pfnpage[256]; static int nmeta;
static u64 pfn_at(u64 j){ return pfnpage[j / 512][j % 512]; }
static void fail(const char *m){ puts("[hr] FATAL: "); puts(m); puts(" -> PSCI SYSTEM_RESET\n");
	register u64 x0 __asm__("x0") = 0x84000009; __asm__ volatile("smc #0" : "+r"(x0) : : "memory"); for (;;) ; }

void main(u64 x0)
{
	u64 t0 = cnt(), f = cntfrq();
	struct hr_params *pr = (struct hr_params *)x0;
	if (x0 < 0x40000000UL || pr->magic != HR_MAGIC) pr = (struct hr_params *)HR_PARAM_ADDR;
	if (pr->magic != HR_MAGIC) fail("no params");
	staging = pr->staging; loaded = pr->loaded; verbose = pr->verbose;
	/* 恒等マップで MMU+キャッシュ on (0-1GB Device/XN, 1-8GB Normal WB) → 以降のコピーは高速 */
	for (int i = 0; i < 512; i++) l1[i] = 0;
	for (int i = 0; i < 8; i++) l1[i] = ((u64)i << 30) | 0x1 | (1UL << 10) | (i ? ((1UL << 2) | (3UL << 8)) : (1UL << 54));
	mmu_on(l1);
	if (verbose){ puts("\n[hr] staging="); puthex(staging); puts(" loaded="); puthex(loaded); puts(" mmu on\n"); }

	u8 *hdr = (u8 *)pg(0);
	const char *sig = (const char *)(hdr + P - 10);
	u32 flags = *(u32 *)(hdr + P - 24); u64 image = *(u64 *)(hdr + P - 32);
	if (sig[0] != 'S' || sig[1] != '1' || sig[8] != 'D') fail("no S1SUSPEND signature");
	if (!(flags & 2)) fail("compressed image (need hibernate=nocompress)");
	if (image >= loaded / P) fail("map0 beyond loaded");
	struct cur c = { (u64 *)pg(image), 0 };
	u64 e_info = next_entry(&c); if (!e_info || e_info >= loaded / P) fail("info entry");
	u8 *info = (u8 *)pg(e_info);
	u64 ttbr1 = *(u64 *)(info + 72), reenter = *(u64 *)(info + 80);
	u64 image_pages = *(u64 *)(info + 416), pages = *(u64 *)(info + 424);
	nmeta = (int)(pages - image_pages - 1);
	if (nmeta <= 0 || nmeta > 256 || pages >= loaded / P) fail("meta/pages");
	for (int k = 0; k < nmeta; k++){ u64 e = next_entry(&c); if (!e || e >= loaded / P) fail("meta entry"); pfnpage[k] = (u64 *)pg(e); }
	u64 npfn = 0, nzero = 0, nbad = 0, nconf = 0, ndefer = 0, lo = ~0UL, hi = 0;
	for (int k = 0; k < nmeta; k++) for (int i = 0; i < 512; i++){
		u64 v = pfnpage[k][i]; if (v == END_OF_MAP) goto done;
		u64 pa = (v & ~ZERO_FLAG) << 12; npfn++; if (v & ZERO_FLAG) nzero++;
		if (pa < lo) lo = pa; if (pa > hi) hi = pa;
		if (!in_ram(pa)) nbad++;
		if (overlaps(pa, staging, staging + loaded) || overlaps(pa, SHIM_LO, SHIM_HI)) nconf++;
		if (pr->uboot_hi && overlaps(pa, pr->uboot_lo, pr->uboot_hi)) ndefer++;
	}
done:
	if (verbose){ puts("[hr] sig=S1SUSPEND map0="); putdec(image); puts(" ttbr1="); puthex(ttbr1); puts(" pfns="); putdec(npfn);
		puts(" data="); putdec(npfn - nzero); puts(" zero="); putdec(nzero); puts(" range="); puthex(lo); puts("-"); puthex(hi + P);
		puts(" bad="); putdec(nbad); puts(" conflict="); putdec(nconf); puts(" defer="); putdec(ndefer); puts("\n"); }
	if (npfn - nzero != image_pages) fail("data count != image_pages");
	if (nbad || nconf) fail("pfn outside RAM or conflicting with staging/shim");
	u64 target = ttbr1 - (VA_SWAPPER_PG_DIR - VA_CPU_RESUME);
	if (reenter != 0xffff80008002b800UL) puts("[hr] WARN: reenter_kernel != System.map _cpu_resume\n");

	/* 散布 (MMU on): 行単位で clean しながら */
	u64 t1 = cnt(); struct cur dc = c;
	for (u64 j = 0; j < npfn; j++){
		u64 v = pfn_at(j), pa = (v & ~ZERO_FLAG) << 12;
		int defer = pr->uboot_hi && overlaps(pa, pr->uboot_lo, pr->uboot_hi);
		if (v & ZERO_FLAG){ if (!defer){ memset((void *)pa, 0, P); clean_range(pa, P); } continue; }
		u64 e = next_entry(&dc); if (!e || e >= loaded / P) fail("data entry beyond loaded");
		if (defer) continue;
		memcpy((void *)pa, (void *)pg(e), P); clean_range(pa, P);
	}
	__asm__ volatile("dsb sy");
	u64 t2 = cnt();
	u32 insn = *(u32 *)target;
	puts("\n[hr] restored "); putdec(npfn); puts(" pages in "); putdec((t2 - t1) * 1000 / f); puts("ms (parse "); putdec((t1 - t0) * 1000 / f);
	puts("ms) cpu_resume="); puthex(target); puts(" insn="); puthex(insn); puts(verbose ? "\n" : " JUMP\n");
	if (insn != 0xaa1f03e0) fail("cpu_resume signature mismatch");

	/* GIC: ブートカーネルが残していたはずの有効化状態 (BL31 初期化後の NS 視点) */
	static const u32 gicd_isen[6] = { 0, 0x1D080014, 0x00008A38, 0x000043FF, 0x03C00004, 0x00300000 };
	for (int i = 1; i < 6; i++) wr32(GICD + 0x100 + i * 4, gicd_isen[i]);
	for (int i = 8; i < 48; i++) wr32(GICD + 0x400 + i * 4, 0xA0A0A0A0);
	wr32(GICD, rd32(GICD) | 0x3);
	wr32(GICR_RD + 0x14, rd32(GICR_RD + 0x14) & ~2u);
	while (rd32(GICR_RD + 0x14) & 4) ;
	for (int i = 0; i < 8; i++) wr32(GICR_SGI + 0x400 + i * 4, 0xA0A0A0A0);
	wr32(GICR_SGI + 0x100, 0x4080007F);
	if (verbose){ puts("[hr] GICD_CTLR="); puthex(rd32(GICD)); puts(" GICR_ISENABLER0="); puthex(rd32(GICR_SGI + 0x100)); puts("\n"); }
	if (verbose) puts("[hr] JUMP\n");
	if (ndefer){                                     /* U-Boot go 経由のみ: U-Boot 領域は MMU off 後に */
		clean_range(SHIM_LO, SHIM_HI - SHIM_LO); __asm__ volatile("dsb sy");
		u64 s; __asm__ volatile("mrs %0, sctlr_el2" : "=r"(s)); s &= ~5UL; __asm__ volatile("msr sctlr_el2, %0; isb; tlbi alle2; dsb sy; isb" :: "r"(s));
		struct cur dc2 = c;
		for (u64 j = 0; j < npfn; j++){
			u64 v = pfn_at(j), pa = (v & ~ZERO_FLAG) << 12;
			if (v & ZERO_FLAG){ if (overlaps(pa, pr->uboot_lo, pr->uboot_hi)) memset((void *)pa, 0, P); continue; }
			u64 e = next_entry(&dc2);
			if (overlaps(pa, pr->uboot_lo, pr->uboot_hi)) memcpy((void *)pa, (void *)pg(e), P);
		}
	}
	jump_mmu_off(target);
}
