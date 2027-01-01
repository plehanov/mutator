"""Код 10 означает только нарушение утверждения; прочие ошибки не являются поимкой."""
import sys

from calculator import largest, total


try:
    assert total([2, 3, 5]) == 10
    assert largest([2, 3, 5]) == 5
except AssertionError:
    sys.exit(10)
