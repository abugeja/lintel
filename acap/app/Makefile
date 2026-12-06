# Lintel ships a prebuilt static Go binary (built in the Dockerfile), so
# there is nothing for acap-build to compile.
PROG = lintel

all: $(PROG)

$(PROG):
	@test -x $(PROG) || (echo "missing prebuilt $(PROG) binary" && false)

clean:
	@true

.PHONY: all clean
