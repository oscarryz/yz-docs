package main

import std "yz/runtime/rt"

type Box struct {
	std.Cown
	n std.Int
	m std.Int
}

func NewBox(n std.Int, m std.Int) *Box {
	return &Box{
		n: n,
		m: m,
	}
}

func (self *Box) String() string {
	return "Box(n: " + std.StringifyRepr(self.n) + ", m: " + std.StringifyRepr(self.m) + ")"
}

func (self *Box) show() std.Unit {
	return std.Print(std.NewString("box ").Plus(self.n.ToStr()).Plus(std.NewString(" ")).Plus(self.m.ToStr()))
}

func (self *Box) Show() std.Unit {
	return std.LazyUnit(std.Schedule(&self.Cown, func() std.Unit {
		return self.show()
	}))
}

func (self *Box) Swap() std.Unit {
	return std.LazyUnit(std.NewThunk(func() std.Unit {
		_bg0 := &std.BocGroup{}
		std.Schedule(&self.Cown, func() std.Unit {
			_st0 := NewBox(self.m, self.n).Show()
			_bg0.Add(func() { _st0.Await() })
			return std.TheUnit
		}).Force()
		_bg0.Wait()
		return std.TheUnit
	}))
}

func (self *Box) Maybe_swap() std.Unit {
	return std.LazyUnit(std.NewThunk(func() std.Unit {
		_bg0 := &std.BocGroup{}
		std.Schedule(&self.Cown, func() std.Unit {
			if self.n.Gt(self.m).GoBool() {
				_st0 := NewBox(self.m, self.n).Show()
				_bg0.Add(func() { _st0.Await() })
			} else {
				_st0 := NewBox(self.n, self.m).Show()
				_bg0.Add(func() { _st0.Await() })
			}
			return std.TheUnit
		}).Force()
		_bg0.Wait()
		return std.TheUnit
	}))
}

func (self *Box) swapped() *Box {
	return NewBox(self.m, self.n)
}

func (self *Box) Swapped() *std.Thunk[*Box] {
	return std.Schedule(&self.Cown, func() *Box {
		return self.swapped()
	})
}

func (self *Box) N() std.Int {
	return self.n
}

func (self *Box) M() std.Int {
	return self.m
}

type _mainBoc struct {
	std.Cown
}

func (self *_mainBoc) String() string {
	return "{ " + "call: {}" + " }"
}

func (self *_mainBoc) Call() std.Unit {
	return std.LazyUnit(std.NewThunk(func() std.Unit {
		_bg0 := &std.BocGroup{}
		var b *Box
		std.Schedule(&self.Cown, func() std.Unit {
			_st0 := NewBox(std.NewInt(3), std.NewInt(4)).Swap()
			_bg0.Add(func() { _st0.Await() })
			_st1 := NewBox(std.NewInt(9), std.NewInt(5)).Maybe_swap()
			_bg0.Add(func() { _st1.Await() })
			_st2 := NewBox(std.NewInt(1), std.NewInt(2)).Swapped()
			_bg0.Add(func() { b = _st2.Force() })
			return std.TheUnit
		}).Force()
		_bg0.Wait()
		_bg1 := &std.BocGroup{}
		_th0 := b.Show()
		_bg1.Add(func() { _th0.Await() })
		_bg1.Wait()
		return std.TheUnit
	}))
}

var Main = &_mainBoc{}

func main() {
	Main.Call().Force()
}
