/* PTP/IP cross-implementation client built against petabyt/libpict.
 *
 * libpict's own PTP engine (operations.c, lib.c, packet.c, ip.c, transport.c) drives every PTP
 * operation below. libpict's CIPA Init helpers are not used because at pinned commit c6a02bc:
 *   - src/ptp.h PtpIpInitPacket has `char device_name[8]` with `// Size ??` and
 *     ptpip_init_command_request() sends fixed sizeof(PtpIpInitPacket)=36 bytes, truncating any
 *     friendly name longer than 3 UTF-16 chars and overwriting version fields; and
 *   - ptpip_init_events() hardcodes params[0]=1 instead of the Connection Number returned in
 *     InitCommandAck, so event binding fails on any session whose connection number != 1.
 * Only InitCommand/InitEvent framing below is done directly over libpict's ptpip_* socket API.
 * Packet send transport for PTP_IP is enabled by test/images/libpict-ptpip.patch (one-line fix
 * to ptp_send_packet() dispatch in src/transport.c).
 */
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#include <libpict.h>

static void le32(uint8_t *p, uint32_t v) {
	p[0] = v & 0xff; p[1] = (v >> 8) & 0xff; p[2] = (v >> 16) & 0xff; p[3] = (v >> 24) & 0xff;
}
static uint32_t rdle32(const uint8_t *p) {
	return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

static long now_ms(void) {
	struct timespec ts;
	clock_gettime(CLOCK_MONOTONIC, &ts);
	return (long)ts.tv_sec * 1000L + ts.tv_nsec / 1000000L;
}

static int cmd_write_all(struct PtpRuntime *r, const uint8_t *b, unsigned int n) {
	unsigned int off = 0;
	while (off < n) {
		int w = ptpip_cmd_write(r, (void *)(b + off), n - off);
		if (w <= 0) return -1;
		off += (unsigned int)w;
	}
	return 0;
}

static int cmd_read_full(struct PtpRuntime *r, uint8_t *b, unsigned int n) {
	unsigned int off = 0;
	long deadline = now_ms() + 5000;
	while (off < n) {
		int got = ptpip_cmd_read(r, b + off, n - off);
		if (got > 0) {
			off += (unsigned int)got;
			continue;
		}
		if (now_ms() > deadline) return -1;
		usleep(10000);
	}
	return 0;
}

static int ev_send_all(struct PtpRuntime *r, const uint8_t *b, unsigned int n) {
	unsigned int off = 0;
	while (off < n) {
		int w = ptpip_event_send(r, (void *)(b + off), n - off);
		if (w <= 0) return -1;
		off += (unsigned int)w;
	}
	return 0;
}

static int ev_read_full(struct PtpRuntime *r, uint8_t *b, unsigned int n) {
	unsigned int off = 0;
	long deadline = now_ms() + 5000;
	while (off < n) {
		int got = ptpip_event_read(r, b + off, n - off);
		if (got > 0) {
			off += (unsigned int)got;
			continue;
		}
		if (now_ms() > deadline) return -1;
		usleep(10000);
	}
	return 0;
}

static int cipa_init(struct PtpRuntime *r, const char *addr, int port, const char *friendly) {
	if (ptpip_connect(r, addr, port, 5000)) return -1;

	/* InitCommandRequest: length(4) type(4)=1 GUID(16) name(UTF16LE+NUL) version(4)=0x00010000 */
	uint8_t pkt[256];
	unsigned int flen = (unsigned int)strlen(friendly);
	unsigned int body_name = (flen * 2) + 2;
	unsigned int total = 8 + 16 + body_name + 4;
	le32(pkt, total);
	le32(pkt + 4, 1);
	const uint8_t guid[16] = {0x10,0x32,0x54,0x76,0x98,0xba,0xdc,0xfe,0x11,0x22,0x33,0x44,0x55,0x66,0x77,0x88};
	memcpy(pkt + 8, guid, 16);
	for (unsigned int i = 0; i < flen; i++) {
		pkt[24 + i*2] = (uint8_t)friendly[i];
		pkt[24 + i*2 + 1] = 0;
	}
	pkt[24 + body_name - 2] = 0;
	pkt[24 + body_name - 1] = 0;
	le32(pkt + 24 + body_name, 0x00010000);

	if (cmd_write_all(r, pkt, total)) return -2;

	uint8_t hdr[8];
	if (cmd_read_full(r, hdr, 8)) return -3;
	uint32_t alen = rdle32(hdr);
	uint32_t atype = rdle32(hdr + 4);
	if (atype != 2 || alen < 20 || alen > 512) {
		fprintf(stderr, "Unexpected InitCommandAck type=%u len=%u\n", atype, alen);
		return -4;
	}
	uint8_t abody[512];
	if (cmd_read_full(r, abody, alen - 8)) return -5;
	uint32_t conn_id = rdle32(abody);
	fprintf(stderr, "libpict session conn_id=%u ack_len=%u\n", conn_id, alen);

	if (ptpip_connect_events(r, addr, port)) return -6;
	uint8_t evpkt[12];
	le32(evpkt, 12);
	le32(evpkt + 4, 3);
	le32(evpkt + 8, conn_id);
	if (ev_send_all(r, evpkt, 12)) return -7;
	uint8_t eack[8];
	if (ev_read_full(r, eack, 8)) return -8;
	if (rdle32(eack) != 8 || rdle32(eack + 4) != 4) {
		fprintf(stderr, "Unexpected InitEventAck: %02x%02x\n", eack[4], eack[5]);
		return -9;
	}
	return 0;
}

/* Returns 0 if a file was downloaded, 1 on error, 2 if handle was a folder. */
static int download_one(struct PtpRuntime *r, uint32_t handle, const char *dir_path, int index) {
	struct PtpObjectInfo oi;
	memset(&oi, 0, sizeof(oi));
	if (ptp_get_object_info(r, handle, &oi)) {
		fprintf(stderr, "GetObjectInfo failed for handle %u\n", handle);
		return 1;
	}
	if (oi.obj_format == 0x3001 || oi.assoc_type == 1) {
		return 2;
	}

	char base[64];
	snprintf(base, sizeof(base), "%s", oi.filename[0] ? oi.filename : "noname");
	for (char *p = base; *p; p++) {
		if (*p == '/' || *p == '\\') *p = '_';
	}

	char out_path[1024];
	snprintf(out_path, sizeof(out_path), "%s/%d_%s", dir_path, index, base);
	FILE *f = fopen(out_path, "wb");
	if (!f) {
		perror("fopen out");
		return 1;
	}

	unsigned int offset = 0;
	const unsigned int chunk = 64 * 1024;
	while (offset < oi.compressed_size) {
		unsigned int want = chunk;
		if (oi.compressed_size - offset < want) want = oi.compressed_size - offset;
		if (ptp_get_partial_object(r, handle, offset, want)) {
			fprintf(stderr, "GetPartialObject failed handle %u at offset %u\n", handle, offset);
			fclose(f);
			return 1;
		}
		unsigned int got = ptp_get_payload_length(r);
		if (got == 0 || got > want || offset + got > oi.compressed_size) {
			fprintf(stderr, "Bad partial length %u (want %u) handle %u\n", got, want, handle);
			fclose(f);
			return 1;
		}
		if (fwrite(ptp_get_payload(r), 1, got, f) != got) {
			perror("fwrite");
			fclose(f);
			return 1;
		}
		offset += got;
	}
	fclose(f);
	printf("FILE %d %s %u\n", index, base, oi.compressed_size);
	return 0;
}

/* Exercises format and parent parameters of GetObjectHandles and asserts invariants. */
static int verify_handle_queries(struct PtpRuntime *r, uint32_t sid) {
	struct PtpArray *folders = NULL;
	if (ptp_get_object_handles(r, sid, 0x3001, 0, &folders)) {
		fprintf(stderr, "GetObjectHandles(format=0x3001) failed\n");
		return 1;
	}
	if (!folders || folders->length == 0) {
		fprintf(stderr, "Expected non-empty association handle list\n");
		free(folders);
		return 1;
	}
	int child_checks = 0;
	for (uint32_t i = 0; i < folders->length; i++) {
		struct PtpObjectInfo foi;
		memset(&foi, 0, sizeof(foi));
		if (ptp_get_object_info(r, folders->data[i], &foi) || foi.obj_format != 0x3001) {
			fprintf(stderr, "Handle %u from format=0x3001 query is not an association\n", folders->data[i]);
			free(folders);
			return 1;
		}
		struct PtpArray *children = NULL;
		if (ptp_get_object_handles(r, sid, 0, folders->data[i], &children)) {
			fprintf(stderr, "GetObjectHandles(parent=%u) failed\n", folders->data[i]);
			free(folders);
			return 1;
		}
		if (children) {
			for (uint32_t j = 0; j < children->length; j++) {
				struct PtpObjectInfo coi;
				memset(&coi, 0, sizeof(coi));
				if (ptp_get_object_info(r, children->data[j], &coi) || coi.parent_obj != folders->data[i]) {
					fprintf(stderr, "Child %u has parent %u, expected %u\n",
						children->data[j], coi.parent_obj, folders->data[i]);
					free(children);
					free(folders);
					return 1;
				}
				child_checks++;
			}
		}
		free(children);
	}
	free(folders);
	if (child_checks == 0) {
		fprintf(stderr, "Expected at least one child from parent-scoped GetObjectHandles\n");
		return 1;
	}

	struct PtpArray *root_only = NULL;
	if (ptp_get_object_handles(r, sid, 0, 0xFFFFFFFF, &root_only)) {
		fprintf(stderr, "GetObjectHandles(parent=0xFFFFFFFF) failed\n");
		return 1;
	}
	if (!root_only || root_only->length == 0) {
		fprintf(stderr, "Expected non-empty root GetObjectHandles result\n");
		free(root_only);
		return 1;
	}
	for (uint32_t i = 0; i < root_only->length; i++) {
		struct PtpObjectInfo roi;
		memset(&roi, 0, sizeof(roi));
		if (ptp_get_object_info(r, root_only->data[i], &roi) || roi.parent_obj != 0) {
			fprintf(stderr, "Root query returned non-root object (parent=%u)\n", roi.parent_obj);
			free(root_only);
			return 1;
		}
	}
	uint32_t root_count = root_only->length;
	free(root_only);
	printf("QUERYCHECK root=%u children=%d OK\n", root_count, child_checks);
	return 0;
}

int main(int argc, char **argv) {
	if (argc < 4) {
		fprintf(stderr, "usage: pict-client <ip> <port> <out_dir>\n");
		return 2;
	}
	const char *ip = argv[1];
	int port = atoi(argv[2]);
	const char *out_dir = argv[3];

	struct PtpRuntime *r = ptp_new(PTP_IP);
	if (!r) return 2;

	int irc = cipa_init(r, ip, port, "pict-oracle");
	if (irc != 0) {
		fprintf(stderr, "cipa_init failed rc=%d\n", irc);
		return 4;
	}
	if (ptp_open_session(r)) {
		fprintf(stderr, "OpenSession failed\n");
		return 6;
	}

	struct PtpDeviceInfo di;
	memset(&di, 0, sizeof(di));
	if (ptp_get_device_info(r, &di)) {
		fprintf(stderr, "GetDeviceInfo failed\n");
		return 7;
	}
	printf("MODEL %s\n", di.model);
	fflush(stdout);

	struct PtpArray *sids = NULL;
	if (ptp_get_storage_ids(r, &sids) || !sids || sids->length == 0) {
		fprintf(stderr, "GetStorageIDs failed\n");
		return 8;
	}

	int files = 0;
	for (uint32_t si = 0; si < sids->length; si++) {
		if (verify_handle_queries(r, sids->data[si]) != 0) {
			free(sids);
			return 12;
		}
		struct PtpArray *handles = NULL;
		if (ptp_get_object_handles(r, sids->data[si], 0, 0, &handles) || !handles || handles->length == 0) {
			fprintf(stderr, "GetObjectHandles(0,0) failed or returned empty list\n");
			free(handles);
			free(sids);
			return 9;
		}
		for (uint32_t hi = 0; hi < handles->length; hi++) {
			int rc = download_one(r, handles->data[hi], out_dir, files);
			if (rc == 1) {
				free(handles);
				free(sids);
				return 10;
			}
			if (rc == 0) {
				files++;
			}
		}
		free(handles);
	}
	free(sids);

	if (files <= 0) {
		fprintf(stderr, "No files downloaded via libpict engine\n");
		return 13;
	}

	if (ptp_close_session(r)) {
		fprintf(stderr, "CloseSession failed\n");
		return 11;
	}
	printf("TOTAL_FILES %d\n", files);
	ptpip_device_close(r);
	ptp_close(r);
	return 0;
}
