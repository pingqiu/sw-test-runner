"""cells.py: a write's bytes decode back to its segment; every kind of
damage decodes to what FUSE-JUDGE r0 calls it."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cells  # noqa: E402

C = cells.CELL


class Cells(unittest.TestCase):
    def test_a_write_at_zero_is_whole(self):
        self.assertEqual(cells.decode(cells.encode('A:1', 0, 4096)), [[0, 4096, 'A:1']])

    def test_an_append_gives_two_segments(self):
        data = cells.encode('A:1', 0, 256) + cells.encode('B:7', 256, 128)
        self.assertEqual(cells.decode(data), [[0, 256, 'A:1'], [256, 128, 'B:7']])

    def test_a_read_from_an_offset(self):
        data = cells.encode('A:1', 0, 512)
        self.assertEqual(cells.decode(data[128:384], base=128), [[128, 256, 'A:1']])

    def test_overwrite_in_the_middle(self):
        data = bytearray(cells.encode('A:1', 0, 512))
        data[128:256] = cells.encode('B:2', 128, 128)
        self.assertEqual(cells.decode(bytes(data)), [[0, 128, 'A:1'], [128, 128, 'B:2'], [256, 256, 'A:1']])

    def test_two_writes_of_one_tag_are_not_merged(self):
        # same tag at different offsets is not one write: index 0 restarts
        data = cells.encode('A:1', 0, 128) + cells.encode('A:1', 128, 128)
        self.assertEqual(cells.decode(data), [[0, 128, 'A:1'], [128, 128, 'A:1']])

    def test_a_placed_write_decodes_wherever_the_kernel_put_it(self):
        # O_APPEND: the writer does not know the offset; its cells name none
        data = cells.encode('A:1', 0, 128) + cells.encode('B:1', 0, 128, placed=True) + cells.encode('A:2', 0, 192, placed=True)
        self.assertEqual(cells.decode(data), [[0, 128, 'A:1'], [128, 128, 'B:1'], [256, 192, 'A:2']])
        self.assertEqual(cells.decode(data[128:], 128), [[128, 128, 'B:1'], [256, 192, 'A:2']])

    def test_a_placed_write_twice_split_or_short_is_more_than_one_record(self):
        rec = cells.encode('A:1', 0, 192, placed=True)
        self.assertEqual(cells.decode(rec + rec), [[0, 192, 'A:1'], [192, 192, 'A:1']])
        other = cells.encode('B:1', 0, 64, placed=True)
        self.assertEqual(cells.decode(rec[:64] + other + rec[128:]), [[0, 64, 'A:1'], [64, 64, 'B:1'], [128, 64, 'A:1']])
        self.assertEqual(cells.decode(rec[64:]), [[0, 128, 'A:1']])

    def test_an_ordinary_cell_still_checks_its_offset(self):
        self.assertEqual(cells.decode(bytes(C) + cells.encode('A:1', 0, 64)), [[0, 64, 'zeros'], [64, 64, 'undecodable']])

    def test_zeros(self):
        data = cells.encode('A:1', 0, 128) + bytes(3 * C)
        self.assertEqual(cells.decode(data), [[0, 128, 'A:1'], [128, 192, 'zeros']])

    def test_a_bit_flip_is_undecodable(self):
        data = bytearray(cells.encode('A:1', 0, 256))
        data[70] ^= 1
        self.assertEqual(cells.decode(bytes(data)), [[0, 64, 'A:1'], [64, 64, 'undecodable'], [128, 128, 'A:1']])

    def test_a_cell_moved_is_undecodable(self):
        # the cells of A:1 shifted by one cell: each checks, none is where A put it
        data = bytes(C) + cells.encode('A:1', 0, 128)
        self.assertEqual(cells.decode(data), [[0, 64, 'zeros'], [64, 128, 'undecodable']])

    def test_cells_swapped(self):
        enc = cells.encode('A:1', 0, 128)
        self.assertEqual(cells.decode(enc[64:] + enc[:64]), [[0, 128, 'undecodable']])

    def test_a_short_tail_is_undecodable(self):
        data = cells.encode('A:1', 0, 128) + b'xx'
        self.assertEqual(cells.decode(data), [[0, 128, 'A:1'], [128, 2, 'undecodable']])

    def test_short_file_of_a_tag(self):
        self.assertEqual(cells.decode(cells.encode('A:1', 0, 4096)[:1024]), [[0, 1024, 'A:1']])

    def test_empty(self):
        self.assertEqual(cells.decode(b''), [])

    def test_refusals(self):
        for tag, off, ln in (('A1', 0, 64), ('A|1:2', 0, 64), ('A:' + 'x' * 30, 0, 64), ('A:1', 10, 64),
                             ('A:1', 0, 100), ('A:1', 0, 0), ('A:1', -64, 64), ('Ä:1', 0, 64)):
            with self.assertRaises(ValueError, msg=(tag, off, ln)):
                cells.encode(tag, off, ln)
        with self.assertRaises(ValueError):
            cells.decode(b'', base=10)

    def test_large_offset_fits(self):
        off = 1 << 40
        self.assertEqual(cells.decode(cells.encode('writer9:99999', off, 192), base=off), [[off, 192, 'writer9:99999']])


if __name__ == '__main__':
    unittest.main()
