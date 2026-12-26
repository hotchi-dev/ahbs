from entry.__main__ import greet


def test_greet() -> None:
    assert greet("x") == "hello, x"
